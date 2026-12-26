//go:build windows

package atomicfile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func rights(t *testing.T, path string) *windows.SECURITY_DESCRIPTOR {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd
}

// setRights gives path the rights sddl spells, and nothing of its folder when
// they are protected (D:P).
func setRights(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	inherit := windows.SECURITY_INFORMATION(windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if protected(sd) {
		inherit = windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|inherit, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

// sharedDir is a folder whose files Everyone (WD) can read.
func sharedDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	setRights(t, dir, "D:(A;OICI;FR;;;WD)")
	return dir
}

func everyoneReads(t *testing.T, path string) bool {
	t.Helper()
	return strings.Contains(entries(rights(t, path)), ";;;WD)")
}

func wantPrivate(t *testing.T, path string) {
	t.Helper()
	want, err := currentUserOnly()
	if err != nil {
		t.Fatal(err)
	}
	if got := rights(t, path); !protected(got) || entries(got) != entries(want) {
		t.Errorf("%s has %s, want %s", filepath.Base(path), got, want)
	}
}

func TestPrivateFileIsLimitedToTheUser(t *testing.T) {
	out := captureWarnings(t)
	dir := sharedDir(t)
	secret, script, shared := filepath.Join(dir, "secret"), filepath.Join(dir, "script"), filepath.Join(dir, "shared")
	// Limited before the first byte.
	if err := WriteFunc(secret, 0o600, func(w io.Writer) error {
		wantPrivate(t, w.(*os.File).Name())
		_, err := w.Write([]byte("x"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(script, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(shared, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantPrivate(t, secret)
	wantPrivate(t, script)
	if protected(rights(t, shared)) || !everyoneReads(t, shared) {
		t.Errorf("a 0644 file has %s, want the rights of its folder", rights(t, shared))
	}
	// Rewritten, and still readable by the user.
	if err := WriteFile(secret, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantPrivate(t, secret)
	if got, err := os.ReadFile(secret); err != nil || string(got) != "y" {
		t.Errorf("secret holds %q, %v", got, err)
	}
	if out.Len() != 0 {
		t.Errorf("reported %q", out)
	}
}

func TestPrivateRewriteOfAnExistingFile(t *testing.T) {
	out := captureWarnings(t)
	user, err := currentUserOnly()
	if err != nil {
		t.Fatal(err)
	}
	own := "(" + entries(user)
	for _, tc := range []struct {
		name, set string // set: the rights given to the file before the rewrite
		protected bool
		everyone  bool
	}{
		{"rights of the folder are replaced", "", true, false},
		{"an added right is kept", "D:(A;;FR;;;WD)", false, true},
		{"a list without inheritance is kept", "D:P(A;;FR;;;WD)" + own, true, true},
		{"a narrower list is kept", "D:P" + own[strings.LastIndex(own, "("):], true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.set == "" {
				dir = sharedDir(t)
			}
			p := filepath.Join(dir, "secret")
			if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.set != "" {
				setRights(t, p, tc.set)
			}
			before := entries(rights(t, p))
			if err := WriteFile(p, []byte("new"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.set == "" {
				wantPrivate(t, p)
			} else if got := entries(rights(t, p)); got != before {
				t.Errorf("the file has %s, want it as it was: %s", got, before)
			}
			if got := rights(t, p); protected(got) != tc.protected || everyoneReads(t, p) != tc.everyone {
				t.Errorf("the file has %s; want protected %v, readable by everyone %v", got, tc.protected, tc.everyone)
			}
			if got, err := os.ReadFile(p); err != nil || string(got) != "new" {
				t.Errorf("the file holds %q, %v", got, err)
			}
		})
	}
	if out.Len() != 0 {
		t.Errorf("reported %q", out)
	}
}

// The two ways a drive refuses: with an error, and by ignoring the rights.
func TestPrivateFileOnADriveWithoutRights(t *testing.T) {
	wasRights, wasRead := privateRights, rightsOf
	t.Cleanup(func() { privateRights, rightsOf = wasRights, wasRead })
	refuses := func() (*windows.SECURITY_DESCRIPTOR, error) { return nil, errors.New("not supported") }
	for _, tc := range []struct {
		name   string
		rights func() (*windows.SECURITY_DESCRIPTOR, error)
		read   func(windows.Handle) (*windows.SECURITY_DESCRIPTOR, error)
		why    string
	}{
		{"cannot be set", refuses, wasRead, "(not supported)"},
		{"are ignored", wasRights, func(windows.Handle) (*windows.SECURITY_DESCRIPTOR, error) {
			return windows.SecurityDescriptorFromString("D:(A;;FA;;;WD)")
		}, "(the drive did not keep the access rights)"},
		{"cannot be read", wasRights, func(windows.Handle) (*windows.SECURITY_DESCRIPTOR, error) { return refuses() }, "(not supported)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := captureWarnings(t)
			privateRights, rightsOf = tc.rights, tc.read
			dir := t.TempDir()
			for _, name := range []string{"a", "b"} {
				p := filepath.Join(dir, name)
				if err := WriteFile(p, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				if got, err := os.ReadFile(p); err != nil || string(got) != "x" {
					t.Errorf("%s holds %q, %v", name, got, err)
				}
			}
			if got := out.String(); strings.Count(got, "Warning:") != 1 || !strings.Contains(got, filepath.Join(dir, "a")) || !strings.Contains(got, tc.why) {
				t.Errorf("reported %q, want one warning about a with %s", got, tc.why)
			}
		})
	}
	// A folder that is not there stays the caller's error.
	privateRights, rightsOf = wasRights, wasRead
	out := captureWarnings(t)
	if err := WriteFile(filepath.Join(t.TempDir(), "no", "f"), nil, 0o600); !errors.Is(err, os.ErrNotExist) || out.Len() != 0 {
		t.Errorf("a missing folder: %v, reported %q", err, out)
	}
}
