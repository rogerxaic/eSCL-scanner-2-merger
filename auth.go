package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// The login is HTTP Basic auth with one account from the environment. It is
// active when AUTH_PASSWORD is set; without it the service stays open, so that
// an existing install keeps working until the operator chooses a password.
//
// A correct login also sets a session cookie, because some browsers do not
// send Basic auth on a websocket handshake.

const (
	sessionCookie  = "scanner_session"
	sessionSeconds = 30 * 24 * 60 * 60
)

// publicPaths need no login: the health check, and static files that browsers
// fetch without credentials.
var publicPaths = map[string]bool{
	"/api/ping":      true,
	"/favicon.ico":   true,
	"/manifest.json": true,
	"/logo192.png":   true,
	"/logo512.png":   true,
	"/robots.txt":    true,
}

func authPassword() string { return os.Getenv("AUTH_PASSWORD") }

func authUsername() string {
	if name := os.Getenv("AUTH_USERNAME"); name != "" {
		return name
	}
	return "scanner"
}

// SetupAuth says at startup whether the service has a login.
func SetupAuth() {
	if authPassword() == "" {
		log.Print("warning: NO LOGIN. Everyone who can reach this port can scan, read, send and delete documents. Set AUTH_PASSWORD")
		return
	}
	log.Printf("login enabled for user %q", authUsername())
}

func sessionToken() string {
	mac := hmac.New(sha256.New, []byte(authPassword()))
	mac.Write([]byte("scanner session v1:" + authUsername()))
	return hex.EncodeToString(mac.Sum(nil))
}

// sameSecret compares in constant time, whatever the lengths are.
func sameSecret(a, b string) bool {
	x, y := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(x[:], y[:]) == 1
}

func requireLogin(c *gin.Context) {
	if authPassword() == "" || publicPaths[c.Request.URL.Path] {
		c.Next()
		return
	}
	if cookie, err := c.Cookie(sessionCookie); err == nil && sameSecret(cookie, sessionToken()) {
		c.Next()
		return
	}
	user, password, ok := c.Request.BasicAuth()
	userOK, passwordOK := sameSecret(user, authUsername()), sameSecret(password, authPassword())
	if !ok || !userOK || !passwordOK {
		c.Header("WWW-Authenticate", `Basic realm="Scanner", charset="UTF-8"`)
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
			"error": "This scanner needs a login. The administrator sets it with AUTH_USERNAME and AUTH_PASSWORD.",
		})
		return
	}
	secure := c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https"
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(sessionCookie, sessionToken(), sessionSeconds, "/", "", secure, true)
	c.Next()
}

// requireSameOrigin refuses changes that a page of another website asks for,
// because a browser adds a saved login to such requests. Clients that are not
// browsers send no Origin header and are not affected. Websocket handshakes are
// checked by the upgrader.
func requireSameOrigin(c *gin.Context) {
	method := c.Request.Method
	origin := c.GetHeader("Origin")
	if method != http.MethodGet && method != http.MethodHead && origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(parsed.Host, c.Request.Host) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Request from another origin refused"})
			return
		}
	}
	c.Next()
}
