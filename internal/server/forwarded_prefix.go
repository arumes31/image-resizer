package server

import "net/http"

// withoutForwardedPrefix discards caller-provided mount prefixes before the
// router sees them. The application serves at the root and does not authorize
// forwarded mount prefixes, regardless of client-IP proxy trust settings.
func withoutForwardedPrefix(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, present := r.Header["X-Forwarded-Prefix"]; present {
			r = r.Clone(r.Context())
			r.Header.Del("X-Forwarded-Prefix")
		}
		next.ServeHTTP(w, r)
	})
}
