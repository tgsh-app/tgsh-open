//go:build !windows

package main

import "os"

func enableQRConsole(_ *os.File) (func(), error) {
	if os.Getenv("TERM") == "dumb" {
		return nil, errQRTerminal
	}
	return func() {}, nil
}
