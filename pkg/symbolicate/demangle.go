package symbolicate

import (
	"bytes"
	"fmt"
	"os/exec"
	"strings"
)

// XcrunSwiftDemangle is a Demangler running Xcode's swift-demangle
// (`swift-demangle` on PATH, else `xcrun swift-demangle`): the names Apple's
// own tools print, `Cart.checkout(discount:)`. It is an upload-time tool,
// run where the dSYMs are made; a machine without it uploads DWARF names.
func XcrunSwiftDemangle() Demangler {
	return func(mangled []string) (map[string]string, error) {
		var argv []string
		if p, err := exec.LookPath("swift-demangle"); err == nil {
			argv = []string{p}
		} else if p, err := exec.LookPath("xcrun"); err == nil {
			argv = []string{p, "swift-demangle"}
		} else {
			return nil, fmt.Errorf("no swift-demangle on PATH and no xcrun: install Xcode (or the Swift toolchain) where you upload dSYMs")
		}
		argv = append(argv, "--simplified", "--compact")
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdin = strings.NewReader(strings.Join(mangled, "\n") + "\n")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("%s: %v: %s", strings.Join(argv, " "), err, strings.TrimSpace(stderr.String()))
		}
		lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
		if len(lines) != len(mangled) {
			return nil, fmt.Errorf("swift-demangle returned %d names for %d", len(lines), len(mangled))
		}
		out := make(map[string]string, len(mangled))
		for i, m := range mangled {
			if d := strings.TrimSpace(lines[i]); d != "" && d != m {
				out[m] = d
			}
		}
		return out, nil
	}
}
