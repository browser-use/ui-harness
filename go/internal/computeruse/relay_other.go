//go:build !unix

package computeruse

import (
	"fmt"
	"os"
)

// RunRelay needs a macOS GUI session.
func RunRelay([]string) int {
	fmt.Fprintln(os.Stderr, "the macOS helper relay needs a logged-in macOS session")
	return 1
}
