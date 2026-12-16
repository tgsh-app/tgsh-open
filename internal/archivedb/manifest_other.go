//go:build !unix && !windows

package archivedb

import "os"

// Without stable file identifiers keep the catalog unproven.
func archiveFileID(string, os.FileInfo) string { return "" }
