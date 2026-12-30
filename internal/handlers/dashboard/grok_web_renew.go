package dashboard

import (
	"context"
	"errors"
	"net/http"
	"time"

	"panrouter/proxy/internal/browserlogin"
	"panrouter/proxy/internal/handlerutil"
	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/proxy/executor"
)

const grokRenewalTimeout = 5 * time.Minute

// HandleGrokWebRenew renews one Grok Web connection's cookie by opening a
// throwaway browser and waiting for a sign-in.
func (h *DashboardHandler) HandleGrokWebRenew(w http.ResponseWriter, r *http.Request) {
	connectionID := getURLParam(r, "id")
	if connectionID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "no connection was named")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), grokRenewalTimeout)
	defer cancel()

	log.Info("grok-web", "renewing a credential", "conn", connectionID)
	outcome, err := executor.RenewGrokCredential(ctx, h.Repo, connectionID)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, browserlogin.ErrNoBrowser):
			status = http.StatusNotImplemented
		case errors.Is(err, context.DeadlineExceeded):
			status = http.StatusGatewayTimeout
		}
		log.Warn("grok-web", "the renewal did not finish", "conn", connectionID, "error", err)
		handlerutil.WriteJSONError(w, status, err.Error())
		return
	}

	log.Info("grok-web", "the renewal finished", "conn", connectionID)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"renewed": outcome.Renewed,
	})
}
