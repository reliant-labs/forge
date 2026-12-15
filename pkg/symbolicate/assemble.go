package symbolicate

import (
	"bytes"
	"crypto/sha256"
	"debug/dwarf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// MaxBuildBytes bounds one build's debug files, uncompressed: an upload past
// it is refused. A large app's dSYMs, every framework included, run to a few
// hundred MB; 2 GiB leaves room for that and stops a wrong directory (a
// whole DerivedData) from being filed.
const MaxBuildBytes int64 = 2 << 30

// Demangler turns mangled Swift names into readable ones. Assemble calls it
// with every Swift linkage name of a dSYM; the names it returns are stored
// beside the dSYM, so the readers never need a demangler of their own.
type Demangler func(mangled []string) (map[string]string, error)

// AssembleOptions configures Assemble.
type AssembleOptions struct {
	// Demangle demangles Swift names; nil keeps the DWARF names (a frame
	// then reads `Cart.checkout`, not `Cart.checkout(discount:)`).
	Demangle Demangler
	// Warn receives what was skipped (a dSYM's names that could not be
	// demangled). Nil discards it.
	Warn func(string)
}

// Assemble files the debug files at inputs into dir, which must not exist,
// and writes its manifest.json. An input is a .dSYM bundle, a directory
// holding .dSYM bundles (an Xcode archive's dSYMs folder), a dSYM's DWARF
// file, an R8/ProGuard mapping.txt or a JavaScript source map; any other
// file is refused (ErrNotDebugFile), and so is a build past MaxBuildBytes.
func Assemble(dir, app, build string, inputs []string, opts AssembleOptions) (Manifest, error) {
	m := Manifest{Schema: ManifestSchema, App: app, Build: build}
	if app == "" || build == "" {
		return m, errors.New("name the app and the build")
	}
	if len(inputs) == 0 {
		return m, errors.New("name at least one debug file: a .dSYM, a mapping.txt or a source map")
	}
	files, err := expandInputs(inputs)
	if err != nil {
		return m, err
	}
	var total int64
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			return m, err
		}
		total += st.Size()
	}
	if total > MaxBuildBytes {
		return m, fmt.Errorf("the debug files total %d MiB, over the %d MiB a build may hold: name the dSYMs, mapping or source maps of the build, not a whole build directory", total>>20, MaxBuildBytes>>20)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return m, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return m, err
	}
	warn := opts.Warn
	if warn == nil {
		warn = func(string) {}
	}
	seen := map[string]string{}
	for _, src := range files {
		data, err := os.ReadFile(src)
		if err != nil {
			return m, err
		}
		mf, extra, err := classify(src, data, opts.Demangle, warn)
		if err != nil {
			return m, err
		}
		if prev, dup := seen[mf.Path]; dup {
			return m, fmt.Errorf("%s and %s are the same debug file (%s): name one", prev, src, mf.Path)
		}
		seen[mf.Path] = src
		if err := writeFileAt(dir, mf.Path, data); err != nil {
			return m, err
		}
		sum := sha256.Sum256(data)
		mf.SHA256, mf.Size = hex.EncodeToString(sum[:]), int64(len(data))
		for p, b := range extra {
			if err := writeFileAt(dir, p, b); err != nil {
				return m, err
			}
		}
		m.Files = append(m.Files, mf)
	}
	mappings := 0
	for _, f := range m.Files {
		if f.Kind == KindMapping {
			mappings++
		}
	}
	if mappings > 1 {
		return m, errors.New("a build has one mapping.txt: name only the release variant's")
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	if err := m.Validate(); err != nil {
		return m, err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return m, err
	}
	return m, os.WriteFile(filepath.Join(dir, ManifestName), append(b, '\n'), 0o644)
}

// expandInputs turns the inputs into files: a .dSYM bundle into its DWARF
// files, a directory into the DWARF files of the .dSYM bundles under it.
func expandInputs(inputs []string) ([]string, error) {
	var out []string
	for _, in := range inputs {
		st, err := os.Stat(in)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, in)
			continue
		}
		found := 0
		err = filepath.WalkDir(in, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && strings.HasSuffix(d.Name(), ".dSYM") {
				dwarfDir := filepath.Join(p, "Contents", "Resources", "DWARF")
				entries, err := os.ReadDir(dwarfDir)
				if err != nil {
					return fmt.Errorf("%s is not a dSYM bundle (no Contents/Resources/DWARF): %w", p, err)
				}
				for _, e := range entries {
					if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
						out = append(out, filepath.Join(dwarfDir, e.Name()))
						found++
					}
				}
				return filepath.SkipDir
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if found == 0 {
			return nil, fmt.Errorf("%w: directory %s holds no .dSYM bundle", ErrNotDebugFile, in)
		}
	}
	return out, nil
}

// classify reads one file, refuses it when it is no debug file, and says
// where in the build it goes; extra are files stored beside it (a dSYM's
// demangled names).
func classify(src string, data []byte, demangle Demangler, warn func(string)) (ManifestFile, map[string][]byte, error) {
	base := filepath.Base(src)
	switch {
	case isMachO(data):
		info, err := ReadAppleDebugInfo(bytes.NewReader(data), base)
		if err != nil {
			return ManifestFile{}, nil, fmt.Errorf("%s: %w", src, err)
		}
		mf := ManifestFile{Kind: KindDSYM, Name: base, Path: path.Join("dsym", info.Images[0].UUID, base)}
		for _, img := range info.Images {
			mf.Images = append(mf.Images, ManifestImage{UUID: img.UUID, Arch: img.Arch})
		}
		var extra map[string][]byte
		if demangle != nil {
			if names := swiftNames(info); len(names) > 0 {
				dm, err := demangle(names)
				if err != nil {
					warn(fmt.Sprintf("%s: Swift names not demangled (%v): frames read their DWARF names", src, err))
				} else if len(dm) > 0 {
					var buf bytes.Buffer
					keys := make([]string, 0, len(dm))
					for k := range dm {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						fmt.Fprintf(&buf, "%s\t%s\n", k, dm[k])
					}
					mf.Names = path.Join("dsym", info.Images[0].UUID, base+".names")
					extra = map[string][]byte{mf.Names: buf.Bytes()}
				}
			}
		}
		return mf, extra, nil
	case looksJSON(data):
		sm, err := ReadSourceMap(data)
		if err != nil {
			return ManifestFile{}, nil, fmt.Errorf("%s: %w", src, err)
		}
		name := sm.File
		if name == "" {
			name = strings.TrimSuffix(base, ".map")
		}
		name = baseName(name)
		return ManifestFile{Kind: KindSourceMap, Name: name, Path: path.Join("sourcemap", name+".map")}, nil, nil
	default:
		if _, err := ReadR8Mapping(bytes.NewReader(data)); err != nil {
			return ManifestFile{}, nil, fmt.Errorf("%s: %w: a debug file is a .dSYM (or its DWARF file), an R8/ProGuard mapping.txt or a JavaScript source map", src, ErrNotDebugFile)
		}
		return ManifestFile{Kind: KindMapping, Path: "mapping/mapping.txt"}, nil, nil
	}
}

func looksJSON(b []byte) bool {
	t := bytes.TrimLeft(b, " \t\r\n\xef\xbb\xbf")
	return len(t) > 0 && t[0] == '{'
}

// swiftNames are the Swift linkage names of a dSYM's functions.
func swiftNames(info *AppleDebugInfo) []string {
	seen := map[string]bool{}
	for _, img := range info.Images {
		r := img.data.Reader()
		for {
			e, err := r.Next()
			if err != nil || e == nil {
				break
			}
			if e.Tag != dwarf.TagSubprogram {
				continue
			}
			if n := linkageName(e); strings.HasPrefix(n, "$s") || strings.HasPrefix(n, "_$s") {
				seen[n] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func writeFileAt(dir, rel string, data []byte) error {
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o644)
}

// CheckBuild verifies that every file a build lists is present and matches
// its checksum: what a reader of a fetched artifact runs before trusting it.
func CheckBuild(b *Build) error {
	for _, f := range b.Manifest.Files {
		fh, err := b.fsys.Open(f.Path)
		if err != nil {
			return fmt.Errorf("manifest lists %s, which is missing: %w", f.Path, err)
		}
		h := sha256.New()
		_, err = io.Copy(h, fh)
		_ = fh.Close()
		if err != nil {
			return err
		}
		if f.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
			return fmt.Errorf("%s does not match its manifest checksum", f.Path)
		}
	}
	return nil
}
