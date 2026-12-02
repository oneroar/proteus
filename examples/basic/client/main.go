// Command client is the example front end: GET /check proxies the API's /hello.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
)

func main() {
	apiURL := os.Getenv("API_URL")
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") })
	mux.HandleFunc("/check", func(w http.ResponseWriter, _ *http.Request) {
		resp, err := http.Get(apiURL + "/hello")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})
	addr := "127.0.0.1:" + os.Getenv("PORT")
	log.Printf("client listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
