package browserlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// ChatGPTAppURL is the page a sign-in has to reach for the session to be
// established.
const ChatGPTAppURL = "https://chatgpt.com/"

// ErrNoChatGPTSignIn means the browser was open but the sign-in never
// completed.
var ErrNoChatGPTSignIn = errors.New("the browser window was closed before the ChatGPT sign-in completed")

type browserCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

// RunChatGPT opens a throwaway browser, waits for a ChatGPT sign-in, reads
// the session cookies out of it, and deletes the browser profile on exit.
func RunChatGPT(ctx context.Context) (*Result, error) {
	binary := FindBrowser()
	if binary == "" {
		return nil, ErrNoBrowser
	}
	displayEnv := resolveDisplayEnv()
	if runtime.GOOS == "linux" && !envNamesDisplay(displayEnv) {
		return nil, errors.New("this machine has no display, so the browser cannot be opened; " +
			"use an Incognito window instead and paste the cookie header")
	}

	profile, err := os.MkdirTemp(browserProfileRoot(binary), "panrouter-chatgpt-login-*")
	if err != nil {
		return nil, fmt.Errorf("create the temporary browser profile: %w", err)
	}
	defer func() { _ = os.RemoveAll(profile) }()

	port, err := freePort()
	if err != nil {
		return nil, fmt.Errorf("allocate a debugging port: %w", err)
	}

	command := exec.CommandContext(ctx, binary,
		fmt.Sprintf("--user-data-dir=%s", profile),
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-allow-origins=*",
		"--no-first-run",
		"--no-default-browser-check",
		"--new-window",
		ChatGPTAppURL,
	)
	command.Env = displayEnv
	if err := command.Start(); err != nil {
		return nil, fmt.Errorf("open the browser: %w", err)
	}
	defer func() {
		if command.Process != nil {
			_ = command.Process.Kill()
			_, _ = command.Process.Wait()
		}
	}()

	exited := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(exited)
	}()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			return nil, ErrNoChatGPTSignIn
		case <-ticker.C:
			result, ok := readChatGPTSession(ctx, port)
			if ok {
				return result, nil
			}
		}
	}
}

func readChatGPTSession(ctx context.Context, port int) (*Result, bool) {
	callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	userAgent, webSocketURL := browserEndpoint(callCtx, port, ChatGPTAppURL)
	if webSocketURL == "" {
		return nil, false
	}

	reply, err := cdpCall(callCtx, webSocketURL, `{"id":1,"method":"Network.getAllCookies"}`)
	if err != nil {
		return nil, false
	}
	var payload struct {
		Cookies []browserCookie `json:"cookies"`
	}
	if err := json.Unmarshal(reply, &payload); err != nil {
		return nil, false
	}

	header, ok := extractChatGPTSessionCookies(payload.Cookies)
	if !ok {
		return nil, false
	}
	return &Result{CookieHeader: header, UserAgent: userAgent}, true
}

func isChatGPTDomain(domain string) bool {
	d := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), ".")
	return d == "chatgpt.com" || strings.HasSuffix(d, ".chatgpt.com")
}

func extractChatGPTSessionCookies(cookies []browserCookie) (string, bool) {
	seen := map[string]string{}
	parts := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		if !isChatGPTDomain(cookie.Domain) || cookie.Name == "" || cookie.Value == "" {
			continue
		}
		if _, exists := seen[cookie.Name]; exists {
			continue
		}
		seen[cookie.Name] = cookie.Value
		parts = append(parts, cookie.Name+"="+cookie.Value)
	}
	if seen["__Secure-next-auth.session-token"] == "" && seen["__Secure-next-auth.session-token.0"] == "" {
		return "", false
	}
	return strings.Join(parts, "; "), true
}
