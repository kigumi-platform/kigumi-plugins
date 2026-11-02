package main

import "net/http"

// home serves the plugin's page at its mount. Placeholder until the full
// home page is written.
func (s *server) home(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte("<!doctype html><title>Home</title><h1>Home</h1>\n"))
}
