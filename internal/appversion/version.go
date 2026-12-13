// Package appversion provides the version shared by the CLI and network client.
package appversion

import "runtime/debug"

// Release is set once by the executable at startup from its linker variable.
var Release string

func Current() string {
	info, _ := debug.ReadBuildInfo()
	return Resolve(info, Release)
}

// Resolve uses only the explicit release or module version, never build settings
// or VCS metadata, which can contain local paths or machine-specific details.
func Resolve(info *debug.BuildInfo, release string) string {
	if release != "" {
		return release
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
