//go:build !windows

package gotdconfig

import "os"

func mkdirQRPrivate(path string) error {
	return os.Mkdir(path, 0700)
}
