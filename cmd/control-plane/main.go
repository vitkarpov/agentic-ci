package main

import (
	"fmt"
	"log"
	"net/http"
)

var version = "dev"

func main() {
	log.Printf("Version %s\n", version)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)

	log.Println("listening on :8080")
	if err := http.ListenAndServe(":8080", mux); err != nil {
		log.Fatal(err)
	}
}

func healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Content-Type", "application/json")
	fmt.Fprint(w, "{\"status\", \"ok\"}")
	w.WriteHeader(http.StatusOK)
}
