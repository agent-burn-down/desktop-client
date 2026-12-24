//go:build darwin

package platform

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// plistParams are the injected values a launchd plist is rendered from. Keeping
// every path a parameter makes the renderer a pure function with a golden test.
type plistParams struct {
	Label      string
	Program    string
	Args       []string
	StdoutPath string
	StderrPath string
}

// exitTimeoutSeconds is how long launchd waits after SIGTERM before SIGKILL.
// It must exceed the daemon's full drain budget (daemon.drainTimeout plus
// daemon.finalFlushTimeout, 15s); launchd's default of 5s cuts the drain short.
const exitTimeoutSeconds = 20

// renderPlist produces the launchd property list for the collector service.
// RunAtLoad starts it on load/login; KeepAlive restarts it if it crashes.
func renderPlist(p plistParams) []byte {
	var b bytes.Buffer
	b.WriteString(xml.Header)
	b.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" " +
		"\"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<plist version=\"1.0\">\n<dict>\n")
	writeStringEntry(&b, "Label", p.Label)
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, arg := range append([]string{p.Program}, p.Args...) {
		fmt.Fprintf(&b, "\t\t<string>%s</string>\n", escape(arg))
	}
	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<true/>\n")
	fmt.Fprintf(&b, "\t<key>ExitTimeOut</key>\n\t<integer>%d</integer>\n", exitTimeoutSeconds)
	writeStringEntry(&b, "StandardOutPath", p.StdoutPath)
	writeStringEntry(&b, "StandardErrorPath", p.StderrPath)
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

// plistNode is one child of the plist's top-level dict: a key or a value.
type plistNode struct {
	XMLName xml.Name
	Text    string   `xml:",chardata"`
	Strings []string `xml:"string"`
}

// plistPort returns the --port value in a plist's ProgramArguments.
func plistPort(data []byte) (int, bool) {
	var top struct {
		Dict struct {
			Nodes []plistNode `xml:",any"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal(data, &top); err != nil {
		return 0, false
	}
	nodes := top.Dict.Nodes
	for i := 0; i+1 < len(nodes); i++ {
		if nodes[i].XMLName.Local == "key" && nodes[i].Text == "ProgramArguments" {
			return portArg(nodes[i+1].Strings)
		}
	}
	return 0, false
}

// portArg reads --port from a command line, in either form. As for `serve`
// itself, the last one wins.
func portArg(args []string) (int, bool) {
	value := ""
	for i, arg := range args {
		if arg == "--port" && i+1 < len(args) {
			value = args[i+1]
		} else if joined, ok := strings.CutPrefix(arg, "--port="); ok {
			value = joined
		}
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}

func writeStringEntry(b *bytes.Buffer, key, value string) {
	fmt.Fprintf(b, "\t<key>%s</key>\n\t<string>%s</string>\n", key, escape(value))
}

// escape XML-encodes a value so paths containing &, <, or quotes stay valid.
func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
