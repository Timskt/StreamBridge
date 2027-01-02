//go:build lite || liteweb

package editor

func (s *Server) configureVariablePersistence(bool) func() { return func() {} }
