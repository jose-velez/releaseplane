package gitguard

import (
	"reflect"
	"testing"
)

func TestArgumentsAlwaysDisableExecutableRepositoryConfiguration(t *testing.T) {
	want := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "filter.lfs.clean=",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.process=",
		"-c", "filter.lfs.required=false",
		"status", "--short",
	}
	if got := Arguments("status", "--short"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Arguments() = %#v, want %#v", got, want)
	}
	if got := InDirectory("/repo", "status"); !reflect.DeepEqual(got[len(got)-3:], []string{"-C", "/repo", "status"}) {
		t.Fatalf("InDirectory() suffix = %#v", got)
	}
}
