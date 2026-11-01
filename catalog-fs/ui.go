package main

import "net/http"

func (s *server) serveUI(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}
