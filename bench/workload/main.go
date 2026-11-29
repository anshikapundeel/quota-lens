package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"quota-lens/internal/diagnostic"
)

const address = "127.0.0.1:8080"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "workload needs serve or drive")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "serve":
		err = serve(os.Args[2:])
	case "drive":
		err = drive(os.Args[2:])
	default:
		err = fmt.Errorf("unknown mode %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func serve(args []string) error {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	rounds := f.Int("rounds", 60000, "SHA-256 rounds per request")
	delay := f.Duration("delay", 0, "extra wait per request")
	if err := f.Parse(args); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/work", func(w http.ResponseWriter, r *http.Request) {
		var digest [32]byte
		copy(digest[:], r.URL.RawQuery)
		for i := 0; i < *rounds; i++ {
			digest = sha256.Sum256(digest[:])
		}
		time.Sleep(*delay)
		_, _ = w.Write(digest[:])
	})
	server := &http.Server{Addr: address, Handler: mux, ReadHeaderTimeout: time.Second}
	return server.ListenAndServe()
}

func drive(args []string) error {
	f := flag.NewFlagSet("drive", flag.ContinueOnError)
	duration := f.Duration("duration", 20*time.Second, "load duration")
	period := f.Duration("period", 400*time.Millisecond, "time between bursts")
	burst := f.Int("burst", 24, "requests per burst")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *duration < *period || *duration > 10*time.Minute || *period < 50*time.Millisecond || *burst < 1 || *burst > 128 {
		return fmt.Errorf("invalid workload duration, period, or burst size")
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConns: 256, MaxIdleConnsPerHost: 256}, Timeout: 2 * time.Second}
	for deadline := time.Now().Add(5 * time.Second); ; {
		resp, err := client.Get("http://" + address + "/ready")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusNoContent {
				break
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("workload server is not ready")
		}
		time.Sleep(50 * time.Millisecond)
	}

	records := make(chan diagnostic.Request, 256)
	encodeDone := make(chan error, 1)
	go func() {
		encoder := json.NewEncoder(os.Stdout)
		var err error
		for request := range records {
			if err == nil {
				err = encoder.Encode(request)
			}
		}
		encodeDone <- err
	}()
	var inflight sync.WaitGroup
	slots := make(chan struct{}, 256)
	start := time.Now().Add(100 * time.Millisecond)
	id := 0
	for offset := time.Duration(0); offset < *duration; offset += *period {
		offered := start.Add(offset)
		time.Sleep(max(0, time.Until(offered)))
		for i := 0; i < *burst; i++ {
			id++
			select {
			case slots <- struct{}{}:
				inflight.Add(1)
				go func(id int, offered time.Time) {
					defer inflight.Done()
					defer func() { <-slots }()
					ok := exchange(client, id, offered)
					records <- diagnostic.Request{Offered: offered.UTC(), Completed: time.Now().UTC(), OK: ok}
				}(id, offered)
			default:
				records <- diagnostic.Request{Offered: offered.UTC(), Completed: time.Now().UTC()}
			}
		}
	}
	inflight.Wait()
	close(records)
	return <-encodeDone
}

func exchange(client *http.Client, id int, offered time.Time) bool {
	ctx, cancel := context.WithDeadline(context.Background(), offered.Add(1500*time.Millisecond))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/work?id="+strconv.Itoa(id), nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	return err == nil && resp.StatusCode == http.StatusOK && n == sha256.Size
}
