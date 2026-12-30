package dashboard

import (
	"net/http"

	"panrouter/proxy/internal/browserlogin"
	"panrouter/proxy/internal/handlerutil"
)

// HandleBrowserStatus reports whether this machine has a browser the
// throwaway-browser sign-in flows can drive. The dashboard reads it to hide
// or disable browser-only actions on a headless VPS where Chromium is not
// installed; normal requests and pasted Cookie-Editor JSON need no browser.
func (h *DashboardHandler) HandleBrowserStatus(w http.ResponseWriter, r *http.Request) {
	path := browserlogin.FindBrowser()
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"available": path != "",
		"path":      path,
	})
}
