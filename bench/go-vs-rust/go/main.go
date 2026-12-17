package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	hashSize    = 64 << 20
	hashRounds  = 5
	copySize    = 64 << 20
	copyRounds  = 3
	parallelSiz = 128 << 20
	parallelRnd = 3
	httpRounds  = 30
	httpArtSize = 1 << 20
)

type Result struct {
	Case         string  `json:"case"`
	Iterations   int     `json:"iterations"`
	Bytes        int64   `json:"bytes"`
	ElapsedMs    float64 `json:"elapsed_ms"`
	OpsPerSec    float64 `json:"ops_per_sec"`
	ThroughputMB float64 `json:"throughput_mb_s"`
	PeakRSSKB    int64   `json:"peak_rss_kb"`
}

type Manifest struct {
	SchemaVersion int     `json:"schema_version"`
	AppID         string  `json:"app_id"`
	Channel       string  `json:"channel"`
	Version       string  `json:"version"`
	Notes         string  `json:"notes"`
	Assets        []Asset `json:"assets"`
}

type Asset struct {
	Name   string `json:"name"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
	Format string `json:"format"`
}

type Event struct {
	Type string `json:"type"`
	Seq  int    `json:"seq"`
	Time string `json:"time"`
	Data struct {
		Status         string `json:"status"`
		CurrentVersion string `json:"current_version"`
		LatestVersion  string `json:"latest_version"`
		Percent        int    `json:"percent"`
		Message        string `json:"message"`
	} `json:"data"`
}

func fillDeterministic(buf []byte) {
	x := uint64(0x9E3779B97F4A7C15)
	for i := range buf {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		buf[i] = byte(x)
	}
}

func peakRSSKB() int64 {
	data, err := os.ReadFile("/proc/self/status")
	if err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "VmHWM:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
						return v
					}
				}
			}
		}
	}
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err == nil {
		if runtime.GOOS == "darwin" {
			return int64(usage.Maxrss) / 1024
		}
		return int64(usage.Maxrss)
	}
	return 0
}

func manifestJSON() string {
	assets := make([]Asset, 0, 50)
	for i := 0; i < 50; i++ {
		assets = append(assets, Asset{
			Name:   fmt.Sprintf("app-%d.0.0-%d.bin", 2, i),
			OS:     "linux",
			Arch:   "amd64",
			URL:    fmt.Sprintf("app-%d.0.0-%d.bin", 2, i),
			SHA256: strings.Repeat(fmt.Sprintf("%02x", (i*37+11)%256), 32),
			Size:   1048576 + i,
			Format: "raw",
		})
	}
	m := Manifest{
		SchemaVersion: 1,
		AppID:         "com.wml.bench",
		Channel:       "stable",
		Version:       "2.0.0",
		Notes:         "benchmark fixture",
		Assets:        assets,
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func ndjsonDoc() string {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		e := Event{Type: "progress", Seq: i, Time: fmt.Sprintf("2026-12-17T12:00:%02dZ", i%60)}
		e.Data.Status = "downloading"
		e.Data.CurrentVersion = "1.0.0"
		e.Data.LatestVersion = "2.0.0"
		e.Data.Percent = i % 100
		e.Data.Message = "downloading artifact chunk"
		line, _ := json.Marshal(e)
		b.Write(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func benchSHA256() Result {
	buf := make([]byte, hashSize)
	fillDeterministic(buf)
	start := time.Now()
	var last [32]byte
	for i := 0; i < hashRounds; i++ {
		buf[0] = byte(i)
		last = sha256.Sum256(buf)
	}
	elapsed := time.Since(start)
	if last[0] == 255 {
		fmt.Fprintln(os.Stderr, "unlikely")
	}
	return finish("sha256", hashRounds, int64(hashSize)*hashRounds, elapsed)
}

func benchJSON() Result {
	doc := manifestJSON()
	const rounds = 20000
	start := time.Now()
	acc := 0
	for i := 0; i < rounds; i++ {
		var m Manifest
		if err := json.Unmarshal([]byte(doc), &m); err != nil {
			panic(err)
		}
		for _, a := range m.Assets {
			acc += a.Size
		}
	}
	elapsed := time.Since(start)
	if acc == -1 {
		fmt.Fprintln(os.Stderr, "unlikely")
	}
	return finish("json_parse", rounds, int64(len(doc))*rounds, elapsed)
}

func benchNDJSON() Result {
	doc := ndjsonDoc()
	lines := strings.Split(strings.TrimSuffix(doc, "\n"), "\n")
	const rounds = 1000
	start := time.Now()
	acc := 0
	for i := 0; i < rounds; i++ {
		for _, line := range lines {
			var e Event
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				panic(err)
			}
			acc += e.Seq
		}
	}
	elapsed := time.Since(start)
	if acc == -1 {
		fmt.Fprintln(os.Stderr, "unlikely")
	}
	return finish("ndjson_parse", rounds, int64(len(doc))*rounds, elapsed)
}

func benchFileCopy() Result {
	dir, err := os.MkdirTemp("", "wmlbench-copy-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	chunk := make([]byte, 64<<10)
	fillDeterministic(chunk)
	f, err := os.Create(src)
	if err != nil {
		panic(err)
	}
	for remaining := copySize; remaining > 0; {
		n := len(chunk)
		if n > remaining {
			n = remaining
		}
		if _, err := f.Write(chunk[:n]); err != nil {
			panic(err)
		}
		remaining -= n
	}
	f.Close()

	buf := make([]byte, 64<<10)
	start := time.Now()
	var total int64
	for i := 0; i < copyRounds; i++ {
		in, err := os.Open(src)
		if err != nil {
			panic(err)
		}
		out, err := os.Create(dst)
		if err != nil {
			panic(err)
		}
		for {
			n, err := in.Read(buf)
			if n > 0 {
				if _, werr := out.Write(buf[:n]); werr != nil {
					panic(werr)
				}
				total += int64(n)
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				panic(err)
			}
		}
		out.Close()
		in.Close()
	}
	elapsed := time.Since(start)
	return finish("file_copy", copyRounds, total, elapsed)
}

func buildTgz(path string) int64 {
	f, err := os.Create(path)
	if err != nil {
		panic(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	content := bytes.Repeat([]byte("wml update archive fixture line\n"), 128)
	var total int64
	for i := 0; i < 400; i++ {
		name := fmt.Sprintf("dir-%02d/file-%03d.txt", i%20, i)
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), ModTime: time.Unix(1700000000, 0)}
		if err := tw.WriteHeader(hdr); err != nil {
			panic(err)
		}
		if _, err := tw.Write(content); err != nil {
			panic(err)
		}
		total += int64(len(content))
	}
	if err := tw.Close(); err != nil {
		panic(err)
	}
	if err := gz.Close(); err != nil {
		panic(err)
	}
	f.Close()
	return total
}

func extractTgz(path, dst string) int64 {
	f, err := os.Open(path)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		panic(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(err)
		}
		target := filepath.Join(dst, hdr.Name)
		if hdr.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(target, 0o755); err != nil {
				panic(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			panic(err)
		}
		out, err := os.Create(target)
		if err != nil {
			panic(err)
		}
		n, err := io.Copy(out, tr)
		if err != nil {
			panic(err)
		}
		out.Close()
		total += n
	}
	return total
}

func benchArchive() Result {
	dir, err := os.MkdirTemp("", "wmlbench-archive-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	fixture := filepath.Join(dir, "fixture.tar.gz")
	fixtureBytes := buildTgz(fixture)
	const rounds = 3
	start := time.Now()
	var total int64
	for i := 0; i < rounds; i++ {
		out := filepath.Join(dir, fmt.Sprintf("out-%d", i))
		if err := os.MkdirAll(out, 0o755); err != nil {
			panic(err)
		}
		total += extractTgz(fixture, out)
	}
	elapsed := time.Since(start)
	_ = fixtureBytes
	return finish("archive_extract", rounds, total, elapsed)
}

func benchHTTP() Result {
	art := make([]byte, httpArtSize)
	fillDeterministic(art)
	sum := sha256.Sum256(art)
	manifest := fmt.Sprintf(
		`{"schema_version":1,"app_id":"com.wml.bench","channel":"stable","version":"2.0.0","notes":"benchmark fixture","assets":[{"name":"app.bin","os":"linux","arch":"amd64","url":"/app.bin","sha256":"%x","size":%d,"format":"raw"}]}`,
		sum, len(art),
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, manifest)
	})
	mux.HandleFunc("/app.bin", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(art)))
		_, _ = w.Write(art)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()
	base := "http://" + ln.Addr().String()

	dir, err := os.MkdirTemp("", "wmlbench-http-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	target := filepath.Join(dir, "app.bin")
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	var totalBytes int64
	start := time.Now()
	for i := 0; i < httpRounds; i++ {
		resp, err := client.Get(base + "/manifest.json")
		if err != nil {
			panic(err)
		}
		doc, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			panic(err)
		}
		totalBytes += int64(len(doc))
		var m Manifest
		if err := json.Unmarshal(doc, &m); err != nil {
			panic(err)
		}
		a := m.Assets[0]
		resp, err = client.Get(base + a.URL)
		if err != nil {
			panic(err)
		}
		payload, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			panic(err)
		}
		totalBytes += int64(len(payload))
		got := sha256.Sum256(payload)
		if fmt.Sprintf("%x", got) != a.SHA256 {
			panic("checksum mismatch")
		}
		tmp := target + ".tmp"
		f, err := os.Create(tmp)
		if err != nil {
			panic(err)
		}
		if _, err := f.Write(payload); err != nil {
			panic(err)
		}
		if err := f.Close(); err != nil {
			panic(err)
		}
		if err := os.Rename(tmp, target); err != nil {
			panic(err)
		}
	}
	elapsed := time.Since(start)
	return finish("http_check", httpRounds, totalBytes, elapsed)
}

func benchParallelHash() Result {
	buf := make([]byte, parallelSiz)
	fillDeterministic(buf)
	workers := 4
	chunk := parallelSiz / workers
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(off int) {
			defer wg.Done()
			for i := 0; i < parallelRnd; i++ {
				part := buf[off : off+chunk]
				part[0] = byte(i)
				sum := sha256.Sum256(part)
				if sum[0] == 255 {
					fmt.Fprintln(os.Stderr, "unlikely")
				}
			}
		}(w * chunk)
	}
	wg.Wait()
	elapsed := time.Since(start)
	return finish("parallel_hash", parallelRnd, int64(parallelSiz)*parallelRnd, elapsed)
}

func finish(name string, iterations int, bytes int64, elapsed time.Duration) Result {
	secs := elapsed.Seconds()
	return Result{
		Case:         name,
		Iterations:   iterations,
		Bytes:        bytes,
		ElapsedMs:    float64(elapsed.Microseconds()) / 1000.0,
		OpsPerSec:    float64(iterations) / secs,
		ThroughputMB: float64(bytes) / (1024 * 1024) / secs,
		PeakRSSKB:    peakRSSKB(),
	}
}

func main() {
	cases := map[string]func() Result{
		"sha256":          benchSHA256,
		"json_parse":      benchJSON,
		"ndjson_parse":    benchNDJSON,
		"file_copy":       benchFileCopy,
		"archive_extract": benchArchive,
		"http_check":      benchHTTP,
		"parallel_hash":   benchParallelHash,
	}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: wml-bench-go <case>")
		os.Exit(2)
	}
	fn, ok := cases[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown case %q\n", os.Args[1])
		os.Exit(2)
	}
	res := fn()
	out, _ := json.Marshal(res)
	fmt.Println(string(out))
}
