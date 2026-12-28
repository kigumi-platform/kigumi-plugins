package main

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
)

// balance puts a load balancer in front of the replicas at addresses, each in
// turn, and answers where it listens. It runs in this program, so on its
// share of the CPUs. It listens on l until stop.
func balance(l net.Listener, addresses []string) (stop func()) {
	var next atomic.Uint64
	urls := make([]*url.URL, len(addresses))
	for i, a := range addresses {
		urls[i] = &url.URL{Scheme: "http", Host: a}
	}
	srv := &http.Server{Handler: &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(urls[next.Add(1)%uint64(len(urls))])
			r.Out.Host = r.In.Host // kigumi's own address, as people open it
			// A person's address, which rate limits go by.
			r.Out.Header["X-Forwarded-For"] = r.In.Header["X-Forwarded-For"]
		},
		Transport:     &http.Transport{MaxIdleConns: 4000, MaxIdleConnsPerHost: 4000},
		FlushInterval: -1, // live updates go on at once
	}}
	go func() { _ = srv.Serve(l) }()
	return func() { _ = srv.Close() }
}
