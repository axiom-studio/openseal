//go:build darwin && !cgo

package darwin

import (
	"fmt"

	"github.com/axiom-studio/openseal/pkg/computer/desktop"
)

// Desktop is never made without cgo.
type Desktop struct{}

// Open refuses: macOS's screen and input APIs need cgo.
func Open() (*Desktop, error) {
	return nil, fmt.Errorf("%w: this build of the bridge was made without cgo, which macOS needs to see and use the screen", desktop.ErrUnsupported)
}
