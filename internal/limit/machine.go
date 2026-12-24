package limit

import "time"

// Systemd is the limit of each systemctl and systemd-run call.
func Systemd() time.Duration { return scaled(30 * time.Second) }
