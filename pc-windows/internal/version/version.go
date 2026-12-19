// Package version keeps the Windows UI and Explorer properties in sync.
// Run go generate ./assets when changing the release number.
package version

import "fmt"

const Major, Minor, Patch = 1, 7, 0

func String() string { return fmt.Sprintf("%d.%d.%d", Major, Minor, Patch) }
