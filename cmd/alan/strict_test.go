package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/host"
)

func TestCLIRunStrict(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	for _, c := range []struct {
		demo string
		want int
	}{
		{"nested", 0},
		{"external", host.ExitUnresolved}, // its server does not say what it did
	} {
		for _, strict := range []bool{false, true} {
			db := filepath.Join(t.TempDir(), "demo.sqlite")
			var out bytes.Buffer
			args := []string{"init", "--db", db, "--demo", c.demo}
			if c.demo == "external" {
				args = append(args, "--endpoint", server.URL)
			}
			if err := runCLI(t.Context(), args, &out); err != nil {
				t.Fatal(err)
			}
			want := 0
			args = []string{"run", "--db", db}
			if strict {
				args, want = append(args, "--strict"), c.want
			}
			out.Reset()
			if err := runCLI(t.Context(), args, &out); host.ExitStatus(err) != want || out.Len() == 0 {
				t.Errorf("%s strict=%v: %v (status %d), want %d; report %q", c.demo, strict, err, host.ExitStatus(err), want, out.String())
			}
		}
	}
}
