package logs

import "os"

// DirModeFor is dirMode, for the tests of the package's own mode rule.
func DirModeFor(current os.FileMode, member bool) os.FileMode { return dirMode(current, member) }
