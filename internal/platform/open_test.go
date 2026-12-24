package platform

import (
	"errors"
	"runtime"
	"testing"
)

func TestOpenURLUsesGOOSAppropriateCommand(t *testing.T) {
	var gotName string
	var gotArgs []string
	orig := commander
	defer func() { commander = orig }()
	commander = func(name string, args ...string) error {
		gotName, gotArgs = name, args
		return nil
	}

	if err := OpenURL("https://app.example/activate?code=ABCD-1234"); err != nil {
		t.Fatalf("OpenURL: %v", err)
	}

	want := map[string]string{"darwin": "open", "windows": "rundll32"}[runtime.GOOS]
	if want == "" {
		want = "xdg-open"
	}
	if gotName != want {
		t.Errorf("command = %q, want %q for GOOS=%s", gotName, want, runtime.GOOS)
	}
	if len(gotArgs) == 0 || gotArgs[len(gotArgs)-1] != "https://app.example/activate?code=ABCD-1234" {
		t.Errorf("args = %v, want the URL as the final argument", gotArgs)
	}
}

func TestOpenURLNeverFatalOnCommandFailure(t *testing.T) {
	orig := commander
	defer func() { commander = orig }()
	commander = func(string, ...string) error {
		return errors.New("no such binary")
	}

	// OpenURL surfaces the error to the caller, but does not panic or block;
	// callers are expected to log-and-continue rather than treat it as fatal.
	if err := OpenURL("https://app.example/activate"); err == nil {
		t.Fatal("expected the stubbed command failure to propagate as an error")
	}
}

func TestNotify(t *testing.T) {
	var gotName string
	var gotArgs []string
	orig := notifyRunner
	defer func() { notifyRunner = orig }()
	notifyRunner = func(name string, args ...string) error {
		gotName, gotArgs = name, args
		return nil
	}

	if err := Notify(`say "hi" \ now`); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if runtime.GOOS != "darwin" {
		if gotName != "" {
			t.Fatalf("ran %q on %s, want no-op", gotName, runtime.GOOS)
		}
		return
	}
	want := `display notification "say \"hi\" \\ now" with title "Agent Burndown"`
	if gotName != "osascript" || len(gotArgs) != 2 || gotArgs[0] != "-e" || gotArgs[1] != want {
		t.Fatalf("ran %q %q, want osascript -e %q", gotName, gotArgs, want)
	}
}

func TestNotifyReturnsCommandFailure(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Notify is a no-op off darwin")
	}
	orig := notifyRunner
	defer func() { notifyRunner = orig }()
	notifyRunner = func(string, ...string) error { return errors.New("boom") }
	if err := Notify("x"); err == nil {
		t.Fatal("expected the command failure to propagate")
	}
}
