package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Each replica gets its share, with the person's address and the address
// they opened.
func TestBalance(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var addresses []string
	for i := range 2 {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, i, " ", r.Host == l.Addr().String(), " ", r.Header["X-Forwarded-For"])
		}))
		defer srv.Close()
		addresses = append(addresses, srv.Listener.Addr().String())
	}
	defer balance(l, addresses)()
	got := map[string]int{}
	for range 10 {
		req, _ := http.NewRequest(http.MethodGet, "http://"+l.Addr().String()+"/x", nil)
		req.Header.Set("X-Forwarded-For", "10.0.0.7")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		got[string(b)]++
	}
	if len(got) != 2 || got["0 true [10.0.0.7]"] != 5 || got["1 true [10.0.0.7]"] != 5 {
		t.Error(got)
	}
}
