package server

import (
	"net/http"

	"github.com/omacom/omarchy-maclab/internal/roles"
	"github.com/omacom/omarchy-maclab/internal/terms"
	"github.com/omacom/omarchy-maclab/internal/web"
)

func init() {
	addPage("GET /terms", roles.Anyone, (*Server).pTerms)
}

func (s *Server) pTerms(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "text", web.Page{Title: "Terms", Data: terms.Shipped()})
}
