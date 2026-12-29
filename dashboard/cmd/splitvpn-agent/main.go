package main

import (
	"log"
	"splitvpn-dashboard/internal/health"
)

func main() { log.Fatal(health.RunAgent()) }
