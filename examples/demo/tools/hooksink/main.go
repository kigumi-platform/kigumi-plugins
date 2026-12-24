// Command hooksink is the demo's webhook receiver: it takes notify-webhook's
// requests, checks their Standard Webhooks signature and age, and logs each
// notification, or CloudEvent an EventSubscription sent (listed at GET
// /events), so the webhook channel's deliveries succeed without a real
// endpoint. What was sent and how it went is on kigumi's Notifications →
// Deliveries page. Demo only: plain HTTP, loopback only.
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// received is a CloudEvent taken, as GET /events lists it.
type received struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	Source       string          `json:"source"`
	Subject      string          `json:"subject,omitempty"`
	Subscription string          `json:"kigumisubscription"`
	Data         json.RawMessage `json:"data,omitempty"`
	Route        string          `json:"route,omitempty"`
	Hook         string          `json:"hook"`
}

var (
	mu     sync.Mutex
	events []received
)

func main() {
	addr := flag.String("listen", "127.0.0.1:8092", "address to take webhooks on")
	secretFile := flag.String("secret-file", "", "file with the signing secret, whsec_<base64>")
	flag.Parse()
	b, err := os.ReadFile(*secretFile)
	if err != nil {
		log.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.TrimSpace(string(b)), "whsec_"))
	if err != nil {
		log.Fatal("the secret is not whsec_<base64>")
	}
	http.HandleFunc("POST /hooks/{name}", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "cannot read the body", http.StatusBadRequest)
			return
		}
		id, ts := r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp")
		if why := check(key, id, ts, r.Header.Get("webhook-signature"), body); why != "" {
			log.Printf("refused %s on %s: %s", id, r.PathValue("name"), why)
			http.Error(w, why, http.StatusUnauthorized)
			return
		}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/cloudevents+json") {
			var ev received
			json.Unmarshal(body, &ev)
			ev.Route, ev.Hook = r.Header.Get("X-Route"), r.PathValue("name")
			mu.Lock()
			events = append(events[max(0, len(events)-499):], ev)
			mu.Unlock()
			log.Printf("event %s on %s: %s %s", id, ev.Hook, ev.Type, ev.Subject)
			fmt.Fprintf(w, "verified and kept %s\n", id)
			return
		}
		var p struct {
			Data struct {
				To           struct{ Ref string }
				Notification struct{ Severity, Title string }
			}
		}
		json.Unmarshal(body, &p)
		log.Printf("webhook %s on %s for %s: [%s] %s", id, r.PathValue("name"), p.Data.To.Ref, p.Data.Notification.Severity, p.Data.Notification.Title)
		fmt.Fprintf(w, "verified and kept %s\n", id)
	})
	// The CloudEvents taken, newest last, for the smoke test.
	http.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"items": events})
	})
	log.Printf("webhooks on http://%s/hooks/<name>", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// check is why a request is refused: a signature that does not match, or a
// timestamp more than five minutes off; "" when it is good.
func check(key []byte, id, ts, sigs string, body []byte) string {
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || id == "" {
		return "no webhook-id or webhook-timestamp"
	}
	if d := time.Since(time.Unix(t, 0)); d > 5*time.Minute || d < -5*time.Minute {
		return "too old or from the future"
	}
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "%s.%s.", id, ts)
	m.Write(body)
	want := "v1," + base64.StdEncoding.EncodeToString(m.Sum(nil))
	for _, s := range strings.Fields(sigs) {
		if hmac.Equal([]byte(s), []byte(want)) {
			return ""
		}
	}
	return "bad signature"
}
