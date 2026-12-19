//go:build !linux && !darwin

package vault

import "io/fs"

func ctime(fs.FileInfo) int64 { return 0 }
