package limit

import "time"

// Quiet is how long a change goes unused before the timer stops it. A stop keeps its data.
func Quiet() time.Duration { return 24 * time.Hour }

// Absent is how long a change's id is in no worktree list before the timer removes what it left.
func Absent() time.Duration { return 7 * 24 * time.Hour }
