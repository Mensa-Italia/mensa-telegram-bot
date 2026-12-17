//go:build !staging

package web

import "net/http"

// IsStagingBuild reports whether this binary was built with the staging tag. Production is
// not: staging_on.go, and the Mock Mensa page in it, are not compiled into this binary.
const IsStagingBuild = false

// registerStaging adds nothing in a production build.
func (s *Server) registerStaging(*http.ServeMux) {}
