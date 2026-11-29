package main

import (
	"log"
	"net/http"
	"os"

	"ai-protocols/internal/a2a"
)

func main() {
	role := os.Getenv("A2A_ROLE")
	if role == "" {
		log.Fatal("A2A_ROLE must be producer or consumer")
	}
	if role != "producer" && role != "consumer" {
		log.Fatal("A2A_ROLE must be producer or consumer")
	}
	port := os.Getenv("A2A_PORT")
	if port == "" {
		port = "8080"
	}
	agent := a2a.NewAgent(role)
	log.Printf("A2A %s listening on :%s", role, port)
	log.Fatal(http.ListenAndServe("0.0.0.0:"+port, agent.Handler()))
}
