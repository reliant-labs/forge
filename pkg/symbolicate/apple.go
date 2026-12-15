package symbolicate

import (
	"bytes"
	"debug/dwarf"
	"debug/macho"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"
)

// ErrNotDebugFile is wrapped by every refusal of a file that is not the
// debug file it was offered as.
var ErrNotDebugFile = errors.New("not a debug file")

// AppleImage is one architecture slice of a dSYM's DWARF file: the debug
// information of one binary (the app, a framework, an extension) of one
// build, keyed by the UUID the linker stamped on it.
type AppleImage struct {
	UUID   string `json:"uuid"`
	Arch   string `json:"arch"`
	Binary string `json:"binary"`

	textVMAddr uint64
	data       *dwarf.Data
	// symbols are the symbol table's defined symbols by name: what a
	// callStackSymbols frame names when it printed `symbol + offset`.
	symbols map[string]uint64

	mu  sync.Mutex
	cus map[dwarf.Offset]*cuIndex
	// names maps a mangled linkage name to its demangled form, when the
	// upload carried them (Build reads <uuid>.names).
	names map[string]string
}

// AppleDebugInfo is what ReadAppleDebugInfo found in a file: its slices.
type AppleDebugInfo struct {
	Images []*AppleImage
}

// ReadAppleDebugInfo reads a Mach-O file holding DWARF (a dSYM's
// Contents/Resources/DWARF/<binary>, thin or universal). binary names the
// images (the file's base name). A file that is no Mach-O, or a slice with
// no UUID or no DWARF, is refused with ErrNotDebugFile.
func ReadAppleDebugInfo(r io.ReaderAt, binary string) (*AppleDebugInfo, error) {
	var files []*macho.File
	if fat, err := macho.NewFatFile(r); err == nil {
		for _, a := range fat.Arches {
			files = append(files, a.File)
		}
	} else if f, err := macho.NewFile(r); err == nil {
		files = append(files, f)
	} else {
		return nil, fmt.Errorf("%w: %s is not a Mach-O file", ErrNotDebugFile, binary)
	}
	info := &AppleDebugInfo{}
	for _, f := range files {
		img, err := newAppleImage(f, binary)
		if err != nil {
			return nil, err
		}
		info.Images = append(info.Images, img)
	}
	return info, nil
}

func newAppleImage(f *macho.File, binary string) (*AppleImage, error) {
	uuid := machoUUID(f)
	if uuid == "" {
		return nil, fmt.Errorf("%w: %s (%s) carries no LC_UUID", ErrNotDebugFile, binary, archName(f.Cpu, f.SubCpu))
	}
	data, err := f.DWARF()
	if err != nil {
		return nil, fmt.Errorf("%w: %s (%s, %s) holds no DWARF: %v", ErrNotDebugFile, binary, archName(f.Cpu, f.SubCpu), uuid, err)
	}
	img := &AppleImage{UUID: uuid, Arch: archName(f.Cpu, f.SubCpu), Binary: binary, data: data, cus: map[dwarf.Offset]*cuIndex{}, symbols: map[string]uint64{}}
	if seg := f.Segment("__TEXT"); seg != nil {
		img.textVMAddr = seg.Addr
	}
	if f.Symtab != nil {
		for _, s := range f.Symtab.Syms {
			// N_STAB entries are debugger notes, not symbols.
			if s.Type&0xe0 != 0 || s.Value == 0 {
				continue
			}
			if _, dup := img.symbols[s.Name]; !dup {
				img.symbols[s.Name] = s.Value
			}
		}
	}
	return img, nil
}

// lcUUID is the load command that carries the image's UUID.
const lcUUID macho.LoadCmd = 0x1b

func machoUUID(f *macho.File) string {
	for _, l := range f.Loads {
		raw := l.Raw()
		if len(raw) < 24 {
			continue
		}
		if macho.LoadCmd(f.ByteOrder.Uint32(raw[0:4])) != lcUUID {
			continue
		}
		u := raw[8:24]
		return fmt.Sprintf("%X-%X-%X-%X-%X", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
	}
	return ""
}

// archName spells a CPU the way Apple's tools do.
func archName(cpu macho.Cpu, sub uint32) string {
	switch cpu {
	case macho.CpuArm64:
		if sub&0xff == 2 {
			return "arm64e"
		}
		return "arm64"
	case macho.CpuAmd64:
		return "x86_64"
	case macho.CpuArm:
		return "armv7"
	case macho.Cpu386:
		return "i386"
	}
	return strings.ToLower(cpu.String())
}

// offsetOfSymbol is the image offset of symbol+off, for a callStackSymbols
// frame. ok is false when the symbol is not in the image's symbol table.
func (img *AppleImage) offsetOfSymbol(symbol string, off uint64) (uint64, bool) {
	for _, name := range []string{symbol, "_" + symbol} {
		if v, ok := img.symbols[name]; ok && v >= img.textVMAddr {
			return v - img.textVMAddr + off, true
		}
	}
	// A stripped app's frames print the Mach-O header, the image base.
	switch symbol {
	case "_mh_execute_header", "__mh_execute_header", "_mh_dylib_header", "__mh_dylib_header":
		return off, true
	}
	return 0, false
}

// lookup resolves an image offset to its frames, innermost (the inlined
// callee that holds the address) first. caller is true for every frame but
// the stack's top one: its address is a return address, the instruction
// after the call, so the call itself is the byte before it.
func (img *AppleImage) lookup(offset uint64, caller bool) []Frame {
	pc := img.textVMAddr + offset
	if caller && pc > 0 {
		pc--
	}
	img.mu.Lock()
	defer img.mu.Unlock()
	r := img.data.Reader()
	cu, err := r.SeekPC(pc)
	if err != nil || cu == nil {
		return nil
	}
	idx, ok := img.cus[cu.Offset]
	if !ok {
		idx = indexCU(img.data, cu)
		img.cus[cu.Offset] = idx
	}
	if idx == nil {
		return nil
	}
	chain := idx.chain(pc)
	if len(chain) == 0 {
		return nil
	}
	// The innermost frame's position is the line table's at pc; each outer
	// frame's is where it called (or inlined) the frame inside it.
	file, line, col := "", 0, 0
	if idx.lines != nil {
		var le dwarf.LineEntry
		if err := idx.lines.SeekPC(pc, &le); err == nil && le.File != nil {
			file, line, col = le.File.Name, le.Line, le.Column
		}
	}
	out := make([]Frame, 0, len(chain))
	for i := len(chain) - 1; i >= 0; i-- {
		n := idx.nodes[chain[i]]
		nm := idx.name(n)
		f := Frame{
			Module: img.Binary, Function: img.displayName(nm), File: file, Line: line, Column: col,
			Symbolicated: true, Inlined: i > 0,
		}
		declFile := nm.declFile
		if declFile == "" {
			declFile = file
		}
		f.key = path.Base(declFile) + "#" + nm.keyName()
		f.InApp = appleInApp(file, nm)
		out = append(out, f)
		file, line, col = idx.file(n.callFile), n.callLine, 0
	}
	return out
}

// displayName is a function's name as a reader expects it: the demangled
// linkage name the upload carried, else the DWARF name qualified by its
// enclosing types, else the linkage name.
func (img *AppleImage) displayName(n dieName) string {
	if n.linkage != "" {
		if d, ok := img.names[n.linkage]; ok && d != "" {
			return d
		}
	}
	if n.name != "" {
		if n.scope != "" {
			return n.scope + "." + n.name
		}
		return n.name
	}
	return n.linkage
}

// appleInApp reports whether a resolved frame is the app's own code: not a
// compiler-generated thunk and not the Swift standard library's code the
// compiler inlined into the app.
func appleInApp(file string, n dieName) bool {
	if file == "" || strings.HasSuffix(file, "<compiler-generated>") {
		return false
	}
	for _, p := range []string{"$ss", "$sS", "_$ss", "_$sS"} {
		if strings.HasPrefix(n.linkage, p) {
			return false
		}
	}
	return true
}

// dieName is what names a function: its DWARF name, the names of the types
// and namespaces enclosing its declaration, and its linkage (mangled) name.
type dieName struct {
	name, scope, linkage string
	declFile             string
}

// keyName is the name a frame's grouping key uses: the bare DWARF name,
// which a specialization or an outlined copy of a function shares with it
// (a linkage name does not), else the linkage name.
func (n dieName) keyName() string {
	if n.name != "" {
		return n.name
	}
	return n.linkage
}

// cuIndex is the functions of one compile unit, as a tree of address ranges.
type cuIndex struct {
	nodes []dieNode
	// decls names every DIE that names something (for abstract_origin and
	// specification references).
	decls map[dwarf.Offset]dieName
	lines *dwarf.LineReader
	files []*dwarf.LineFile
	data  *dwarf.Data
}

type dieNode struct {
	ranges   [][2]uint64
	depth    int
	own      dieName
	ref      dwarf.Offset // abstract_origin or specification, 0 if none
	callFile int
	callLine int
}

func (c *cuIndex) file(i int) string {
	if i < 0 || i >= len(c.files) || c.files[i] == nil {
		return ""
	}
	return c.files[i].Name
}

// name resolves a node's name through its abstract origin or specification.
func (c *cuIndex) name(n dieNode) dieName {
	nm := n.own
	if n.ref == 0 {
		return nm
	}
	d, ok := c.decls[n.ref]
	if !ok {
		if d, ok = c.readDecl(n.ref); !ok {
			return nm
		}
	}
	return nm.fill(d)
}

// readDecl reads a DIE outside this unit (a DW_FORM_ref_addr reference): its
// own name only, unqualified.
func (c *cuIndex) readDecl(off dwarf.Offset) (dieName, bool) {
	r := c.data.Reader()
	r.Seek(off)
	e, err := r.Next()
	if err != nil || e == nil {
		return dieName{}, false
	}
	n := dieName{linkage: linkageName(e)}
	n.name, _ = e.Val(dwarf.AttrName).(string)
	c.decls[off] = n
	return n, true
}

// chain is the indexes of the nodes whose ranges hold pc, outermost first.
func (c *cuIndex) chain(pc uint64) []int {
	var out []int
	for i, n := range c.nodes {
		for _, r := range n.ranges {
			if pc >= r[0] && pc < r[1] {
				out = append(out, i)
				break
			}
		}
	}
	// Nested ranges: depth orders them.
	sort.SliceStable(out, func(a, b int) bool { return c.nodes[out[a]].depth < c.nodes[out[b]].depth })
	return out
}

func linkageName(e *dwarf.Entry) string {
	if s, ok := e.Val(dwarf.AttrLinkageName).(string); ok {
		return s
	}
	// DW_AT_MIPS_linkage_name: what older compilers wrote.
	if s, ok := e.Val(dwarf.Attr(0x2007)).(string); ok {
		return s
	}
	return ""
}

// scopeTags are the DIEs whose names qualify the functions declared in them.
// A Swift module (DW_TAG_module) does not: Apple's tools show
// `Cart.checkout`, not `Shop.Cart.checkout`.
var scopeTags = map[dwarf.Tag]bool{
	dwarf.TagNamespace: true, dwarf.TagStructType: true, dwarf.TagClassType: true,
	dwarf.TagUnionType: true, dwarf.TagEnumerationType: true, dwarf.TagInterfaceType: true,
}

// indexCU walks one compile unit and indexes its subprograms and inlined
// subroutines.
func indexCU(d *dwarf.Data, cu *dwarf.Entry) *cuIndex {
	idx := &cuIndex{decls: map[dwarf.Offset]dieName{}, data: d}
	if lr, err := d.LineReader(cu); err == nil && lr != nil {
		idx.lines = lr
		idx.files = lr.Files()
	}
	r := d.Reader()
	r.Seek(cu.Offset)
	if _, err := r.Next(); err != nil { // the unit itself
		return nil
	}
	// refs are the DIEs that take their name from another (an abstract
	// origin, a specification), resolved once every DIE is read.
	refs := map[dwarf.Offset]dwarf.Offset{}
	// scopes is the qualifier of each open parent's children.
	scopes := []string{""}
	for {
		e, err := r.Next()
		if err != nil || e == nil || e.Tag == dwarf.TagCompileUnit {
			break
		}
		if e.Tag == 0 {
			// The end of a parent's children.
			if len(scopes) > 1 {
				scopes = scopes[:len(scopes)-1]
			}
			continue
		}
		scope := scopes[len(scopes)-1]
		name, _ := e.Val(dwarf.AttrName).(string)
		n := dieName{name: name, scope: scope, linkage: linkageName(e)}
		if df, ok := e.Val(dwarf.AttrDeclFile).(int64); ok {
			n.declFile = idx.file(int(df))
		}
		if n.name != "" || n.linkage != "" {
			idx.decls[e.Offset] = n
		}
		var ref dwarf.Offset
		if v, ok := e.Val(dwarf.AttrAbstractOrigin).(dwarf.Offset); ok {
			ref = v
		} else if v, ok := e.Val(dwarf.AttrSpecification).(dwarf.Offset); ok {
			ref = v
		}
		if ref != 0 {
			refs[e.Offset] = ref
		}
		if e.Tag == dwarf.TagSubprogram || e.Tag == dwarf.TagInlinedSubroutine {
			if ranges, _ := d.Ranges(e); len(ranges) > 0 {
				node := dieNode{ranges: ranges, depth: len(scopes) - 1, own: n, ref: ref}
				if cf, ok := e.Val(dwarf.AttrCallFile).(int64); ok {
					node.callFile = int(cf)
				}
				if cl, ok := e.Val(dwarf.AttrCallLine).(int64); ok {
					node.callLine = int(cl)
				}
				idx.nodes = append(idx.nodes, node)
			}
		}
		if e.Children {
			child := scope
			if scopeTags[e.Tag] && name != "" {
				if child != "" {
					child += "."
				}
				child += name
			}
			scopes = append(scopes, child)
		}
	}
	// A DIE that refers on (an inlined subroutine to its abstract origin, that
	// to its declaration's specification) takes what it lacks from the DIE it
	// refers to. Chains are short; a few rounds settle every one of them.
	for round := 0; round < 4; round++ {
		changed := false
		for off, ref := range refs {
			target, ok := idx.decls[ref]
			if !ok {
				continue
			}
			own := idx.decls[off]
			merged := own.fill(target)
			if merged != own {
				idx.decls[off] = merged
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return idx
}

// fill takes from t what n lacks.
func (n dieName) fill(t dieName) dieName {
	if n.name == "" {
		n.name, n.scope = t.name, t.scope
	}
	if n.linkage == "" {
		n.linkage = t.linkage
	}
	if n.declFile == "" {
		n.declFile = t.declFile
	}
	return n
}

// isMachO reports whether b starts like a Mach-O file, thin or universal.
func isMachO(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	for _, magic := range [][]byte{
		{0xfe, 0xed, 0xfa, 0xce}, {0xce, 0xfa, 0xed, 0xfe}, // 32-bit
		{0xfe, 0xed, 0xfa, 0xcf}, {0xcf, 0xfa, 0xed, 0xfe}, // 64-bit
		{0xca, 0xfe, 0xba, 0xbe}, // universal
	} {
		if bytes.Equal(b[:4], magic) {
			return true
		}
	}
	return false
}
