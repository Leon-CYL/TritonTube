// Sequential and concurrent closed-loop segment replay from the Compose network.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

func read(i int) []byte {
	r, e := http.Get(fmt.Sprintf("http://web:8080/content/resource/chunk-0-%05d.m4s", i+1))
	if e != nil {
		return nil
	}
	defer r.Body.Close()
	data, e := io.ReadAll(r.Body)
	if e != nil || r.StatusCode != 200 {
		return nil
	}
	return data
}
func main() {
	http.DefaultClient.Timeout = 15 * time.Second
	http.DefaultTransport.(*http.Transport).MaxIdleConnsPerHost = 64
	var ref [12][]byte
	var sizes []int
	for i := range ref {
		ref[i] = read(i)
		if len(ref[i]) == 0 {
			panic("segment missing")
		}
		sizes = append(sizes, len(ref[i]))
	}
	for _, n := range []int{1, 8, 32, 64} {
		const count = 1024
		samples := make([]int64, count)
		var wg sync.WaitGroup
		gate := make(chan struct{})
		for j := 0; j < n; j++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				for i := j; i < count; i += n {
					k := (i/n + j) % len(ref)
					start := time.Now()
					if bytes.Equal(read(k), ref[k]) {
						samples[i] = time.Since(start).Microseconds()
					} else {
						samples[i] = -1
					}
				}
			}()
		}
		start := time.Now()
		close(gate)
		wg.Wait()
		json.NewEncoder(os.Stdout).Encode(map[string]any{"clients": n, "seconds": time.Since(start).Seconds(), "us": samples, "sizes": sizes})
	}
}
