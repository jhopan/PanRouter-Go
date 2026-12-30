package dashboard

import (
	"context"
	"errors"
	"net/http"

	"panrouter/proxy/internal/browserlogin"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/log"
)

var grokBrowserLoginRun = browserlogin.RunGrok

// HandleGrokWebBrowserLogin opens a throwaway browser, waits for a Grok
// sign-in, and returns the captured session cookie header.
func (h *DashboardHandler) HandleGrokWebBrowserLogin(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), browserLoginTimeout)
	defer cancel()

	log.Info("grok-web", "opening a browser for the sign-in")
	result, err := grokBrowserLoginRun(ctx)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, browserlogin.ErrNoBrowser):
			status = http.StatusNotImplemented
		case errors.Is(err, context.DeadlineExceeded):
			status = http.StatusGatewayTimeout
		}
		log.Warn("grok-web", "the browser sign-in did not finish", "error", err)
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}

	log.Info("grok-web", "the browser sign-in finished")
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"cookie": result.CookieHeader,
	})
}
