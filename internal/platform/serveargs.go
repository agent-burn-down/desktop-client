//go:build darwin || windows

package platform

import "strconv"

// serveArgs are the arguments the service runs the collector with. The port is
// always explicit, so a reinstall cannot move the collector to the default.
func serveArgs(port int, repo string) []string {
	args := []string{"serve", "--port", strconv.Itoa(port)}
	if repo != "" {
		args = append(args, "--repo="+repo)
	}
	return args
}
