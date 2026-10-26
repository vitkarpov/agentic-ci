package main

import (
	"log"
	"net/http"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

var version = "dev"

func main() {
	log.Printf("version %s", version)

	store := run.NewMemoryStore()
	srv := api.NewServer(store)

	log.Println("listening on :8080")
	if err := http.ListenAndServe(":8080", srv.Routes()); err != nil {
		log.Fatal(err)
	}
}
