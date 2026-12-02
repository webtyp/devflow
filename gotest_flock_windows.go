//go:build windows

package devflow

import "os"

func gotestFlockTryExclusive(_ *os.File) bool { return true }
func gotestFlockUnlock(_ *os.File)            {}
