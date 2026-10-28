package main

import (
	"log"
	"net/http"

	"github.com/vitkarpov/agentic-ci/internal/api"
	"github.com/vitkarpov/agentic-ci/internal/config"
	"github.com/vitkarpov/agentic-ci/internal/run"
)

var version = "dev"

func main() {
	log.Printf("version %s", version)

	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	store := run.NewMemoryStore()
	srv := api.NewServer(store)

	log.Println("listening on" + cfg.Addr)
	if err := http.ListenAndServe(cfg.Addr, srv.Routes()); err != nil {
		log.Fatal(err)
	}
}
