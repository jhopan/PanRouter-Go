package chat

import (
	"crypto/sha256"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"panrouter/proxy/internal/constants"
	"panrouter/proxy/internal/log"
	"panrouter/proxy/internal/models"
	"panrouter/proxy/internal/providers"
	internalproxy "panrouter/proxy/internal/proxy"
)

// maxProxyClients caps rotating-proxy growth: each entry pins a Transport
// plus idle sockets, so unbounded distinct URLs (residential rotation)
// would leak descriptors without eviction.
const maxProxyClients = 128

// strictCachePrefix namespaces the InsecureStrict-free, no-direct-replay
// variants in proxyClients: a strict pool and a lax one may point at the same
// URL, and sharing a client would leak the strict decision onto whichever
// connection asked second.
const strictCachePrefix = "strict\x00"

// relayCachePrefix namespaces relay clients in proxyClients. A relay and an
// HTTP proxy can name the same URL — a pool typed "http" whose host is a
// vercel.app deployment is recognised as a relay — so the two variants must not
// share a cache entry.
const relayCachePrefix = "relay\x00"

// tokenCacheSuffix keeps two pools with the same URL and different relay tokens
// from sharing a cached transport. It hashes the token so the raw secret never
// sits in a map key.
func tokenCacheSuffix(token string) string {
	if strings.TrimSpace(token) == "" {
		return ""
	}
	return fmt.Sprintf("\x00tok:%x", sha256.Sum256([]byte(strings.TrimSpace(token))))
}

var (
	proxyClientsMu sync.RWMutex
	proxyClients   = make(map[string]*http.Client)
	// proxyPoolLogged tracks pool IDs already announced at debug level so the
	// "routing via proxy" line appears once per pool, not on every request.
	proxyPoolLogged sync.Map
)

// logProxyOnce records proxy usage once per pool at debug level, e.g.
// proxy routing requests via proxy pool pool=abc123 url=http://... type=http
// Run with LOG_LEVEL=debug and grep for "proxy" to confirm traffic uses the pool.
func logProxyOnce(poolID, proxyURLStr, proxyType string) {
	if poolID == "" {
		return
	}
	if _, loaded := proxyPoolLogged.LoadOrStore(poolID, true); loaded {
		return
	}
	if proxyType == "" {
		proxyType = "http"
	}
	log.Debug("proxy", "routing requests via proxy pool", "pool", poolID, "url", proxyURLStr, "type", proxyType)
}

// GetClientForConnection returns an http.Client configured with ProxyPool transport if set.
// A connection bound to a pool that cannot serve traffic gets an error instead of a
// client: silently dropping the pool would send the request out from the real IP,
// which is the one thing the assignment exists to prevent.
func (h *ChatHandler) GetClientForConnection(connData *ConnectionData) (*http.Client, error) {
	return h.getClientForConnection(connData)
}

// ResolveClientForStoredConnection returns the HTTP client configured for a
// stored connection row (per-connection pool, provider-level pool fallback,
// edge relay, or legacy proxy URL), matching chat routing. When h.Repo is nil,
// pool lookups are skipped so Repo-less tests keep working.
func (h *ChatHandler) ResolveClientForStoredConnection(conn *models.ProviderConnection) (*http.Client, error) {
	if conn == nil {
		return h.Client, nil
	}
	var connData ConnectionData
	if conn.Data != "" {
		if err := json.Unmarshal([]byte(conn.Data), &connData); err != nil {
			return nil, fmt.Errorf("parse connection data: %w", err)
		}
	}
	if connData.ProxyPoolID == "" {
		if poolID, ok := connData.ProviderSpecificData["proxyPoolId"].(string); ok && poolID != "" && poolID != "__none__" {
			connData.ProxyPoolID = poolID
		}
	}
	if h.Repo != nil {
		if connData.ProxyPoolID == "" && providers.ResolveAlias(conn.Provider) == "agnes" {
			if blockPools := h.agnesBlockPoolMap(conn.Provider); blockPools != nil {
				connData.ProxyPoolID = blockPools[conn.ID]
			}
		}
		h.applyProviderProxyPool(&connData, conn.Provider)
	} else {
		connData.ProxyPoolID = ""
	}
	return h.getClientForConnection(&connData)
}

func (h *ChatHandler) getClientForConnection(connData *ConnectionData) (*http.Client, error) {
	if connData == nil {
		return h.Client, nil
	}

	var proxyURLStr string
	var proxyType string
	var relayToken string
	// The row's own flag, which the pool below may override. Seeding it here is
	// what makes a legacy connection's strict setting mean anything: the
	// declaration alone would leave it false for every connection that is not
	// bound to a pool.
	strictProxy := connData.StrictProxy
	// Whether the operator meant this connection to leave through a proxy at
	// all. Upstream gates its strictProxy refusal on exactly this
	// (decolua/9router#4333): executors such as Qoder set strictProxy to mean
	// "do not replay this request directly if the proxy fails" — a replayed
	// COSY signature answers 403 — not "a proxy must exist". With nothing
	// configured those callers must keep working direct, so a strict flag
	// alone may never turn into an error.
	proxyIntended := connData.ProxyPoolID != ""

	// 1. Resolve from ProxyPool. A pool that cannot serve traffic (deleted,
	// inactive, or carrying no URL) makes the request fail: silently going
	// direct would publish the operator's egress IP, which is the one thing a
	// proxy was assigned to prevent, and the dashboard would keep showing the
	// connection as proxied.
	if connData.ProxyPoolID != "" {
		pool, err := h.Repo.GetProxyPool(connData.ProxyPoolID)
		switch {
		case err != nil || pool == nil:
			log.Warn("proxy", "assigned pool not found", "pool", connData.ProxyPoolID)
			return nil, fmt.Errorf("proxy pool %q is assigned but does not exist", connData.ProxyPoolID)
		case !pool.IsActive:
			log.Warn("proxy", "assigned pool is inactive", "pool", connData.ProxyPoolID)
			return nil, fmt.Errorf("proxy pool %q is assigned but inactive", connData.ProxyPoolID)
		}
		proxyURLStr = pool.NextURL()
		if proxyURLStr == "" {
			log.Warn("proxy", "assigned pool has no url", "pool", connData.ProxyPoolID)
			return nil, fmt.Errorf("proxy pool %q is assigned but carries no url", connData.ProxyPoolID)
		}
		proxyType = pool.Type
		strictProxy = pool.StrictProxy
		relayToken = pool.RelayToken
		// Name the pool for the log line. The lookup already happened, so this
		// costs nothing, and "Vercel Relay" answers a question a UUID cannot.
		connData.ResolvedProxyPool = pool.Name

		if pool.IsEdgeRelay() {
			// A relay is an HTTPS endpoint that forwards on x-relay-target /
			// x-relay-path, not a CONNECT proxy: dialing it with http.ProxyURL
			// answers "malformed HTTP status code" (see db.ProxyPool.IsEdgeRelay).
			//
			// The client carries the relay as a RoundTripper, so every provider
			// — including one added later, and every request an executor builds
			// itself — leaves through the relay without provider-specific code.
			// The dial moves; the request keeps the URL it was built for.
			logProxyOnce(connData.ProxyPoolID, proxyURLStr, proxyType)
			return h.relayClientWithToken(proxyURLStr, relayToken, strictProxy), nil
		}
	}

	// 2. Fallback to legacy connection proxy
	if proxyURLStr == "" {
		proxyEnabled := connData.ConnectionProxyEnabled
		proxyURL := connData.ConnectionProxyURL
		if connData.ProviderSpecificData != nil {
			if u, ok := connData.ProviderSpecificData["vercelRelayUrl"].(string); ok && strings.TrimSpace(u) != "" {
				return h.relayClient(strings.TrimSpace(u)), nil
			}
			if en, ok := connData.ProviderSpecificData["connectionProxyEnabled"].(bool); ok {
				proxyEnabled = en
			}
			if u, ok := connData.ProviderSpecificData["connectionProxyUrl"].(string); ok {
				proxyURL = u
			}
			if sp, ok := connData.ProviderSpecificData["strictProxy"].(bool); ok {
				strictProxy = sp
			}
		}
		if proxyEnabled || strings.TrimSpace(proxyURL) != "" {
			proxyIntended = true
		}
		if proxyEnabled && proxyURL != "" {
			proxyURLStr = proxyURL
			proxyType = "http"
		}
	}

	if proxyURLStr == "" {
		if strictProxy && proxyIntended {
			// Strict mode means "never leave over the direct IP". A connection
			// that names a proxy, has one enabled, or is bound to a pool, but
			// resolves no usable URL, is exactly that case: an empty or
			// discarded URL would otherwise go straight out from the real
			// address while the dashboard shows it proxied (#4333).
			log.Error("proxy", "strict proxy enabled but none resolved", "pool", connData.ProxyPoolID, "proxyUrl", connData.ConnectionProxyURL)
			return nil, fmt.Errorf("%w: the connection enables a proxy but resolves none", internalproxy.ErrStrictProxyRequired)
		}
		return h.Client, nil
	}
	logProxyOnce(connData.ProxyPoolID, proxyURLStr, proxyType)

	parsedURL, err := url.Parse(proxyURLStr)
	if err == nil && (parsedURL.Scheme == "" || parsedURL.Host == "") {
		err = fmt.Errorf("no scheme or host in %q", proxyURLStr)
	}
	if err != nil {
		log.Warn("proxy", "invalid proxy pool url", "pool", connData.ProxyPoolID, "url", proxyURLStr, "error", err)
		// The operator named a proxy and the transport cannot dial it. Under a
		// strict connection that is a refusal, not a reason to leave directly.
		if connData.ProxyPoolID != "" {
			// The connection is bound to this pool, so a URL the transport
			// cannot parse is a broken assignment, not a missing one.
			return nil, fmt.Errorf("proxy pool %q has an unparseable url", connData.ProxyPoolID)
		}
		if strictProxy {
			log.Error("proxy", "strict proxy enabled but proxy url invalid", "url", proxyURLStr)
			return nil, fmt.Errorf("%w: unparseable proxy url %q", internalproxy.ErrStrictProxyRequired, proxyURLStr)
		}
		return h.Client, nil
	}

	if proxyType == "http" || proxyType == "socks5" || proxyType == "socks" || proxyType == "" ||
		strings.HasPrefix(parsedURL.Scheme, "http") || strings.HasPrefix(parsedURL.Scheme, "socks") {
		cacheKey := proxyURLStr + tokenCacheSuffix(relayToken)
		if strictProxy {
			cacheKey = strictCachePrefix + cacheKey
		}
		proxyClientsMu.RLock()
		client, ok := proxyClients[cacheKey]
		proxyClientsMu.RUnlock()
		if ok {
			return client, nil
		}

		proxyClientsMu.Lock()
		defer proxyClientsMu.Unlock()
		if client, ok = proxyClients[cacheKey]; ok {
			return client, nil
		}
		// Evict idle sockets of a random victim when over cap (amortized O(1);
		// exact LRU is overkill — URLs are hot or dead, never warm).
		if len(proxyClients) >= maxProxyClients {
			for victimURL, victim := range proxyClients {
				victim.CloseIdleConnections()
				delete(proxyClients, victimURL)
				break
			}
		}

		baseTransport := internalproxy.NewSafeTransportForProxy(parsedURL.String())
		var roundTripper http.RoundTripper = baseTransport
		if strings.TrimSpace(relayToken) != "" {
			baseTransport = internalproxy.NewSafeTransportForProxyWithToken(parsedURL.String(), relayToken)
			roundTripper = internalproxy.WithProxyRelayAuth(baseTransport, relayToken)
		}
		var timeout time.Duration
		if h.Client != nil {
			timeout = h.Client.Timeout
		}
		client = &http.Client{
			Transport: roundTripper,
			Timeout:   timeout,
		}
		if strictProxy {
			// The marker travels with the client, so every caller that dials a
			// strict pool — the chat forwarder, the media lanes, the executors —
			// refuses the direct replay in proxy.DoRequest without having to
			// thread a flag through each of them.
			client = internalproxy.ForbidDirectReplay(client)
		}
		proxyClients[cacheKey] = client
		return client, nil
	}

	// A pool type the transport cannot dial falls back to the connection's
	// plain client. Relay pools never reach here: they are answered above.
	return h.Client, nil
}

// relayClient is the client a relay pool hands out: the connection's own client
// with an edge relay wrapped around its transport.
//
// Clients are cached per relay URL for the same reason the CONNECT ones are —
// each pins a transport and its idle sockets — and the cache is the same map,
// namespaced so a relay and an HTTP proxy on one URL cannot share an entry.
func (h *ChatHandler) relayClient(relayURL string) *http.Client {
	return h.relayClientWithToken(relayURL, "", false)
}

func (h *ChatHandler) relayClientWithToken(relayURL, relayToken string, strictProxy bool) *http.Client {
	cacheKey := relayCachePrefix + relayURL + tokenCacheSuffix(relayToken)
	if strictProxy {
		cacheKey = strictCachePrefix + cacheKey
	}
	proxyClientsMu.RLock()
	client, ok := proxyClients[cacheKey]
	proxyClientsMu.RUnlock()
	if ok {
		return client
	}

	proxyClientsMu.Lock()
	defer proxyClientsMu.Unlock()
	if client, ok = proxyClients[cacheKey]; ok {
		return client
	}
	if len(proxyClients) >= maxProxyClients {
		for victimURL, victim := range proxyClients {
			victim.CloseIdleConnections()
			delete(proxyClients, victimURL)
			break
		}
	}
	// Relay traffic dials the relay itself, so it must not inherit a fallback
	// transport that could replay a relay refusal from the host's own IP.
	clone := http.Client{}
	if h.Client != nil {
		clone.Timeout = h.Client.Timeout
	}
	clone.Transport = internalproxy.RelayTransportWithToken(relayURL, relayToken, constants.DefaultHTTPTransportConfig.NewTransport())
	if strictProxy {
		clone.Transport = internalproxy.ForbidDirectReplay(&clone).Transport
	}
	proxyClients[cacheKey] = &clone
	return &clone
}
