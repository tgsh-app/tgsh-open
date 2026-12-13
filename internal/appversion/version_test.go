package appversion

import (
	"runtime/debug"
	"testing"
)

func TestResolve(t *testing.T) {
	for _, tc := range []struct {
		name, release, module, want string
	}{
		{name: "empty", want: "dev"},
		{name: "development", module: "(devel)", want: "dev"},
		{name: "module", module: "v1.2.3", want: "v1.2.3"},
		{name: "release", release: "v1.2.3-rc.1", module: "v1.2.2", want: "v1.2.3-rc.1"},
		{name: "release without module", release: "commit-synthetic", want: "commit-synthetic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &debug.BuildInfo{
				Path: "synthetic-private-path",
				Main: debug.Module{Version: tc.module},
				Settings: []debug.BuildSetting{
					{Key: "vcs.revision", Value: "synthetic-private-revision"},
					{Key: "-ldflags", Value: "synthetic-private-build-setting"},
				},
			}
			if got := Resolve(info, tc.release); got != tc.want {
				t.Fatalf("version = %q, want %q", got, tc.want)
			}
		})
	}
	if got := Resolve(nil, ""); got != "dev" {
		t.Fatalf("version without build info = %q", got)
	}
	if got := Resolve(nil, "v1.2.3"); got != "v1.2.3" {
		t.Fatalf("release without build info = %q", got)
	}
}

func TestCurrentUsesRelease(t *testing.T) {
	previous := Release
	t.Cleanup(func() { Release = previous })
	Release = "v1.2.3"
	if got := Current(); got != Release {
		t.Fatalf("current version = %q, want %q", got, Release)
	}
}
