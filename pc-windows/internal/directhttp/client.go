// Package directhttp keeps application requests independent of proxy environment variables.
package directhttp

import "net/http"

// Preserve the standard pool and timeouts without modifying process-wide defaults.
var Client = func() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return &http.Client{Transport: t}
}()
