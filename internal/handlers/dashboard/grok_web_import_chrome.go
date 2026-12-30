package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"panrouter/proxy/internal/browsercookies"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/log"
)

const grokCookieDomain = "grok.com"

// HandleGrokWebImportChrome reads a Grok Web session out of a browser that is
// already signed in.
func (h *DashboardHandler) HandleGrokWebImportChrome(w http.ResponseWriter, r *http.Request) {
	request, ok := decodeImportChromeRequest(w, r)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), importChromeTimeout)
	defer cancel()

	dbPath, err := browserCookiesFindDB(strings.TrimSpace(request.Profile))
	if err != nil {
		log.Warn("grok-web", "no browser cookie database was found", "error", err)
		handlerutil.WriteJSONError(w, http.StatusNotFound, err.Error())
		return
	}

	result, err := browserCookiesReadDomain(ctx, dbPath, grokCookieDomain)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, browsercookies.ErrNoKey) {
			status = http.StatusNotImplemented
		} else if errors.Is(err, browsercookies.ErrNoDatabase) {
			status = http.StatusNotFound
		}
		log.Warn("grok-web", "the browser's cookies could not be read", "path", dbPath, "error", err)
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}

	if result == nil || !grokCookiesHaveSession(result) {
		handlerutil.WriteJSONError(w, http.StatusNotFound,
			"that browser profile holds no Grok session cookies — sign in to grok.com in it first")
		return
	}

	log.Info("grok-web", "a session was read out of a browser", "path", dbPath)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"cookie":  result.Header,
		"warning": importChromeWarning(dbPath, result),
	})
}

func grokCookiesHaveSession(result *browsercookies.Result) bool {
	if result == nil || result.Header == "" {
		return false
	}
	for _, c := range result.Cookies {
		if c.Name == "sso" && strings.TrimSpace(c.Value) != "" {
			return true
		}
	}
	return false
}
