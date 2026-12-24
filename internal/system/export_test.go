package system

// Die leaves the check as one that was killed does: its name and its place are free, and all it made is there.
func (s *System) Die() {
	s.held.Release()
	s.release()
}
