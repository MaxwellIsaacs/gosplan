package state

// Path returns the path of the store's database file. The run directories
// live next to it: filepath.Join(filepath.Dir(s.Path()), "runs", run).
func (s *Store) Path() string { return s.path }
