package config

// Do not clone the device list or wait for a settings write on the Win32
// message thread. A missed read leaves the existing icon in place.
func (s *Store) TaskbarOptions() (scope, color string, ok bool) {
	if !s.mu.TryRLock() {
		return "", "", false
	}
	defer s.mu.RUnlock()
	return s.cfg.TaskbarScope, s.cfg.TaskbarColor, true
}
