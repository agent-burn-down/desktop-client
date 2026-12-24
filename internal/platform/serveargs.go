//go:build darwin || windows

package platform

import "strconv"

// serveArgs are the arguments the service runs the collector with. The port is
// always explicit, so a reinstall cannot move the collector to the default.
func serveArgs(port int) []string {
	return []string{"serve", "--port", strconv.Itoa(port)}
}
