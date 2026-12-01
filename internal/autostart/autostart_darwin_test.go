//go:build darwin

package autostart

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPlistCommandRoundTripWithSpacesAndXMLCharacters(t *testing.T) {
	old := runLaunchctl
	runLaunchctl = func(...string) ([]byte, error) { return nil, nil }
	t.Cleanup(func() { runLaunchctl = old })
	path := filepath.Join(t.TempDir(), "agent.plist")
	want := []string{"/Applications/Tongtu Tools/Tongtu & Helper.app/Contents/MacOS/tongtu", "start", "--hidden"}
	if err := writePlist(path, "test.agent", want); err != nil {
		t.Fatal(err)
	}
	got, err := readPlistCmd(path)
	if err != nil {
		t.Fatal(err)
	}
	if args := splitCmdArgs(got); !reflect.DeepEqual(args, want) {
		t.Fatalf("round trip args = %#v, want %#v (command %q)", args, want, got)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary plist remains: %v", err)
	}
}

func TestSplitCommandLinePreservesAppPathSpaces(t *testing.T) {
	want := []string{"/Applications/Tongtu Beta.app/Contents/MacOS/tongtu", "__recover"}
	if got := splitCmdArgs(RecoverCommand(want[0])); !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}
