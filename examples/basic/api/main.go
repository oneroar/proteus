// Command api is the example backend: it checks Postgres is reachable and,
// when GREETER_URL is set, creates a greeting in the mocked Greeter API. Run
// with -migrate, it stands in for a migration: it reaches Postgres and exits.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	dbURL, greeterURL := os.Getenv("DATABASE_URL"), os.Getenv("GREETER_URL")
	if len(os.Args) > 1 && os.Args[1] == "-migrate" {
		if err := dialDatabase(dbURL); err != nil {
			log.Fatal(err)
		}
		fmt.Println("migrated")
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("/hello", func(w http.ResponseWriter, _ *http.Request) {
		if err := dialDatabase(dbURL); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		result := map[string]any{"db": "ok"}
		if greeterURL != "" {
			greeting, err := createGreeting(greeterURL)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			result["greeting"] = greeting
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(result)
	})
	addr := "127.0.0.1:" + os.Getenv("PORT")
	log.Printf("api listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func dialDatabase(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("parse DATABASE_URL: %w", err)
	}
	conn, err := net.DialTimeout("tcp", u.Host, 2*time.Second)
	if err != nil {
		return fmt.Errorf("database unreachable: %w", err)
	}
	return conn.Close()
}

func createGreeting(baseURL string) (json.RawMessage, error) {
	resp, err := http.Post(baseURL+"/greetings", "application/x-www-form-urlencoded", strings.NewReader("name=demo"))
	if err != nil {
		return nil, fmt.Errorf("greeter unreachable: %w", err)
	}
	defer resp.Body.Close()
	var body json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode greeter response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("greeter returned %d: %s", resp.StatusCode, body)
	}
	return body, nil
}
