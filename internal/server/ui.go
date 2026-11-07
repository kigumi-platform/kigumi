package server

import (
	"net/http"
)

const (
	uiCapability = "ui.v1"
)

// uiAsset serves GET|HEAD /_kigumi/ui/<file>: a static file of the ui.v1
// provider, public so that the login page can load the shell.
func (s *server) uiAsset(w http.ResponseWriter, r *http.Request) {
	sw, rid, label, finish := s.observe(w, r)
	defer finish()
	sw.system = true

	p := s.providerFor(sw, uiCapability, "")
	if p == nil {
		return
	}
	*label = p.Name
	s.forward(sw, r, forwardSpec{
		target:          p,
		rid:             rid,
		path:            pluginCapPrefix + "/" + uiCapability + "/" + r.PathValue("file"),
		public:          true,
		unreachableCode: "provider_unreachable",
	})
}
