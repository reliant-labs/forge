package cli

import (
	"fmt"
	"io"
	"sync"

	"github.com/reliant-labs/forge/pkg/release"
)

// privateChangesPublishedNoted remembers the envs already warned about.
var privateChangesPublishedNoted sync.Map

// notePrivateChangesPublished warns, once per env, when the env declares
// private changes and reader's control plane would still serve them to
// browsers (release.BundleReader.PrivateChangesWarning).
func notePrivateChangesPublished(w io.Writer, env string, shape release.Shape, reader *release.BundleReader) {
	msg := reader.PrivateChangesWarning(env, shape)
	if msg == "" {
		return
	}
	if _, seen := privateChangesPublishedNoted.LoadOrStore(env, true); !seen {
		fmt.Fprintf(w, "[bundle] Warning: %s\n", msg)
	}
}
