package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/av-elier/kworkerd/internal/stagercontract"
)

func TestRunPurgeCLI(t *testing.T) {
	const canary = "CANARY_PURGE_CLI_SECRET"

	t.Run("contract validation and precedence", func(t *testing.T) {
		cases := []struct {
			name    string
			args    []string
			want    int
			wantMsg string
			forbid  []string
		}{
			{"missing contract", []string{"purge", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1"}, stagercontract.ExitUsage, msgInvalidContract, nil},
			{"old contract 4", []string{"purge", "--contract=4"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, []string{"4"}},
			{"old contract 5", []string{"purge", "--contract=5"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, []string{"5"}},
			{"future contract 7", []string{"purge", "--contract=7"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, []string{"7"}},
			{"duplicate contract", []string{"purge", "--contract=6", "--contract=6"}, stagercontract.ExitUsage, msgInvalidContract, nil},
			{"help returns usage", []string{"purge", "--help"}, stagercontract.ExitUsage, "usage: stager purge", nil},
			{"unknown eq flag before mismatch", []string{"purge", "--future=" + canary, "--contract=4"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, []string{canary}},
			{"bool flag advances to mismatch", []string{"purge", "--allow-http-bucket-endpoints", "--contract=4"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, nil},
			{"value flag skips value to mismatch", []string{"purge", "--bucket-prefix", "x", "--contract=4"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, nil},
			{"value flag consumes --contract=4", []string{"purge", "--bucket-prefix", "--contract=4"}, stagercontract.ExitUsage, msgInvalidContract, nil},
			{"purge-deadline value flag skips value to mismatch", []string{"purge", "--purge-deadline", "2m", "--contract=4"}, stagercontract.ExitContractMismatch, msgUnsupportedContract, nil},
			{"purge-deadline value flag consumes --contract=4", []string{"purge", "--purge-deadline", "--contract=4"}, stagercontract.ExitUsage, msgInvalidContract, nil},
			{"duplicate bucket-prefix", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1"}, stagercontract.ExitUsage, "invalid purge flags", nil},
			{"empty optional endpoint", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--endpoint="}, stagercontract.ExitUsage, "empty optional purge flag", nil},
			{"empty optional purge-deadline", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--purge-deadline="}, stagercontract.ExitUsage, "empty optional purge flag", nil},
			{"invalid purge-deadline short", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--purge-deadline=14s"}, stagercontract.ExitUsage, "invalid --purge-deadline", nil},
			{"invalid purge-deadline long", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--purge-deadline=61m"}, stagercontract.ExitUsage, "invalid --purge-deadline", nil},
			{"invalid purge-deadline garbage", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--purge-deadline=" + canary}, stagercontract.ExitUsage, "invalid --purge-deadline", []string{canary}},
			{"positional arg rejected", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "extra"}, stagercontract.ExitUsage, "unexpected positional", nil},
			{"gs rejects endpoint", []string{"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--endpoint=https://example.com"}, stagercontract.ExitUsage, "gs://", nil},
			{"gs rejects region", []string{"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--region=us-east1"}, stagercontract.ExitUsage, "gs://", nil},
			{"gs rejects ca-file", []string{"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--ca-file=/tmp/ca.pem"}, stagercontract.ExitUsage, "gs://", nil},
			{"gs rejects allow-http-bucket-endpoints=false", []string{"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--allow-http-bucket-endpoints=false"}, stagercontract.ExitUsage, "gs://", nil},
			{"page-size 0", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--page-size=0"}, stagercontract.ExitUsage, "invalid --page-size", nil},
			{"page-size 1001", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--page-size=1001"}, stagercontract.ExitUsage, "invalid --page-size", nil},
			{"invalid prefix cross-ns canary", []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/bad-ns/w1/" + canary, "--worker-namespace=ns", "--worker-name=w1"}, stagercontract.ExitUsage, "invalid purge prefix", []string{canary}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				code, outStr, errStr, procStr := captureRun(t, tc.args)
				if code != tc.want {
					t.Fatalf("code=%d want=%d stderr=%q", code, tc.want, errStr)
				}
				if tc.wantMsg != "" && !strings.Contains(errStr, tc.wantMsg) {
					t.Fatalf("stderr=%q missing %q", errStr, tc.wantMsg)
				}
				combined := outStr + errStr + procStr
				for _, f := range tc.forbid {
					if strings.Contains(combined, f) {
						t.Fatalf("leaked %q in output: %q", f, combined)
					}
				}
			})
		}
	})

	t.Run("S3 happy path and sanitized output", func(t *testing.T) {
		dir := t.TempDir()
		credsPath := filepath.Join(dir, "creds")
		if err := os.WriteFile(credsPath, []byte("AWS_ACCESS_KEY_ID=AK\nAWS_SECRET_ACCESS_KEY="+canary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		page := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				if page == 0 {
					page++
					_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>p2</NextContinuationToken><Contents><Key>ns/w1/secret-%s-1</Key></Contents><Contents><Key>ns/w1/k2</Key></Contents></ListBucketResult>`, canary)
					return
				}
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>ns/w1/k3</Key></Contents></ListBucketResult>`)
				return
			}
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<DeleteResult/>`))
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		}))
		t.Cleanup(srv.Close)

		code, outStr, errStr, procStr := captureRun(t, []string{
			"purge", "--contract=6",
			"--bucket-prefix=s3://mybucket/ns/w1/",
			"--worker-namespace=ns", "--worker-name=w1",
			"--endpoint=" + srv.URL,
			"--creds-file=" + credsPath,
			"--allow-http-bucket-endpoints=true",
			"--page-size=2",
			"--purge-deadline=2m",
		})
		if code != stagercontract.ExitOK {
			t.Fatalf("S3 purge code=%d stderr=%q", code, errStr)
		}
		if outStr != "purged bucket=mybucket deleted=3 pages=2\n" {
			t.Fatalf("stdout = %q", outStr)
		}
		if strings.Contains(outStr+errStr+procStr, canary) {
			t.Fatalf("canary leaked: out=%q err=%q proc=%q", outStr, errStr, procStr)
		}
	})

	t.Run("fractional purge-deadline 15.5s accepted and round-trips", func(t *testing.T) {
		dir := t.TempDir()
		credsPath := filepath.Join(dir, "creds")
		if err := os.WriteFile(credsPath, []byte("AWS_ACCESS_KEY_ID=AK\nAWS_SECRET_ACCESS_KEY="+canary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>ns/w1/k1</Key></Contents></ListBucketResult>`)
				return
			}
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<DeleteResult/>`))
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		}))
		t.Cleanup(srv.Close)

		code, outStr, errStr, procStr := captureRun(t, []string{
			"purge", "--contract=6",
			"--bucket-prefix=s3://mybucket/ns/w1/",
			"--worker-namespace=ns", "--worker-name=w1",
			"--endpoint=" + srv.URL,
			"--creds-file=" + credsPath,
			"--allow-http-bucket-endpoints=true",
			"--purge-deadline=15.5s",
		})
		if code != stagercontract.ExitOK {
			t.Fatalf("fractional deadline code=%d stderr=%q", code, errStr)
		}
		if outStr != "purged bucket=mybucket deleted=1 pages=1\n" {
			t.Fatalf("stdout = %q", outStr)
		}
		if strings.Contains(outStr+errStr+procStr, canary) {
			t.Fatalf("canary leaked: out=%q err=%q proc=%q", outStr, errStr, procStr)
		}
	})

	t.Run("GCS happy paths with key file and ambient metadata", func(t *testing.T) {
		gcsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]string{{"name": "ns/w1/obj1"}},
				})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(gcsSrv.Close)

		tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-" + canary, "expires_in": 3600})
		}))
		t.Cleanup(tokSrv.Close)

		metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Metadata-Flavor") != "Google" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Metadata-Flavor", "Google")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "meta-" + canary})
		}))
		t.Cleanup(metaSrv.Close)

		origBase, origTok, origMeta := gcsBaseURL, gcsTokenURL, gcpMetadataURL
		t.Cleanup(func() { gcsBaseURL, gcsTokenURL, gcpMetadataURL = origBase, origTok, origMeta })
		gcsBaseURL, gcsTokenURL, gcpMetadataURL = gcsSrv.URL, tokSrv.URL, metaSrv.URL

		// Key file path.
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		pkcs8, err := x509.MarshalPKCS8PrivateKey(rsaKey)
		if err != nil {
			t.Fatal(err)
		}
		pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
		saBytes, _ := json.Marshal(map[string]string{
			"client_email": "purge@example.iam.gserviceaccount.com",
			"private_key":  string(pemKey),
		})
		saPath := filepath.Join(t.TempDir(), "sa.json")
		if err := os.WriteFile(saPath, saBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		code, outStr, errStr, procStr := captureRun(t, []string{
			"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/",
			"--worker-namespace=ns", "--worker-name=w1", "--creds-file=" + saPath,
		})
		if code != stagercontract.ExitOK || outStr != "purged bucket=mybucket deleted=1 pages=1\n" {
			t.Fatalf("GCS key-file purge: code=%d out=%q err=%q", code, outStr, errStr)
		}
		if strings.Contains(outStr+errStr+procStr, canary) {
			t.Fatalf("canary leaked in GCS key-file purge")
		}

		// Ambient metadata path (no --creds-file).
		code, outStr, errStr, procStr = captureRun(t, []string{
			"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/",
			"--worker-namespace=ns", "--worker-name=w1",
		})
		if code != stagercontract.ExitOK || outStr != "purged bucket=mybucket deleted=1 pages=1\n" {
			t.Fatalf("GCS ambient purge: code=%d out=%q err=%q", code, outStr, errStr)
		}
		if strings.Contains(outStr+errStr+procStr, canary) {
			t.Fatalf("canary leaked in GCS ambient purge")
		}
	})

	t.Run("formatPurgeError hides non-StagerError text", func(t *testing.T) {
		if got := formatPurgeError(errors.New(canary)); got != "internal purge error" || strings.Contains(got, canary) {
			t.Fatalf("formatPurgeError leaked: %q", got)
		}
	})
}

func TestRunPurgeS3AddressingStyle(t *testing.T) {
	const canary = "CANARY_PURGE_STYLE_SECRET"
	valid := []string{"purge", "--contract=6", "--bucket-prefix=s3://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1"}

	t.Run("flag validation", func(t *testing.T) {
		cases := []struct {
			name    string
			args    []string
			want    int
			wantMsg string
		}{
			{name: "invalid value", args: append(append([]string{}, valid...), "--s3-addressing-style=bogus"), want: stagercontract.ExitUsage, wantMsg: "invalid --s3-addressing-style"},
			{name: "empty value", args: append(append([]string{}, valid...), "--s3-addressing-style="), want: stagercontract.ExitUsage, wantMsg: "empty optional purge flag"},
			{name: "uppercase value rejected", args: append(append([]string{}, valid...), "--s3-addressing-style=Path"), want: stagercontract.ExitUsage, wantMsg: "invalid --s3-addressing-style"},
			{name: "gs refuses the flag", args: []string{"purge", "--contract=6", "--bucket-prefix=gs://mybucket/ns/w1/", "--worker-namespace=ns", "--worker-name=w1", "--s3-addressing-style=path"}, want: stagercontract.ExitUsage, wantMsg: "gs://"},
			{name: "virtual-hosted accepted past flag validation", args: append(append([]string{}, valid...), "--s3-addressing-style=virtual-hosted", "--page-size=0"), want: stagercontract.ExitUsage, wantMsg: "invalid --page-size"},
			{name: "path accepted past flag validation", args: append(append([]string{}, valid...), "--s3-addressing-style=path", "--page-size=0"), want: stagercontract.ExitUsage, wantMsg: "invalid --page-size"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				code, outStr, errStr, procStr := captureRun(t, tc.args)
				if code != tc.want {
					t.Fatalf("code=%d want=%d stderr=%q", code, tc.want, errStr)
				}
				if !strings.Contains(errStr, tc.wantMsg) {
					t.Fatalf("stderr=%q missing %q", errStr, tc.wantMsg)
				}
				if strings.Contains(outStr+errStr+procStr, canary) {
					t.Fatalf("canary leaked: out=%q err=%q proc=%q", outStr, errStr, procStr)
				}
			})
		}
	})

	t.Run("checkContractFlag treats the flag as a value flag", func(t *testing.T) {
		// Space-separated invocation: the scanner must skip the value and still
		// find the trailing contract mismatch.
		code, _, errStr, _ := captureRun(t, []string{"purge", "--s3-addressing-style", "path", "--contract=4"})
		if code != stagercontract.ExitContractMismatch || !strings.Contains(errStr, msgUnsupportedContract) {
			t.Fatalf("space-separated value flag: code=%d stderr=%q", code, errStr)
		}
		// The value flag consumes a following --contract token as its value.
		code, _, errStr, _ = captureRun(t, []string{"purge", "--s3-addressing-style", "--contract=4"})
		if code != stagercontract.ExitUsage || !strings.Contains(errStr, msgInvalidContract) {
			t.Fatalf("consumed contract: code=%d stderr=%q", code, errStr)
		}
	})

	t.Run("path happy path purges through a custom endpoint", func(t *testing.T) {
		dir := t.TempDir()
		credsPath := filepath.Join(dir, "creds")
		if err := os.WriteFile(credsPath, []byte("AWS_ACCESS_KEY_ID=AK\nAWS_SECRET_ACCESS_KEY="+canary+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprintf(w, `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>ns/w1/k1</Key></Contents></ListBucketResult>`)
				return
			}
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`<DeleteResult/>`))
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		}))
		t.Cleanup(srv.Close)

		code, outStr, errStr, procStr := captureRun(t, []string{
			"purge", "--contract=6",
			"--bucket-prefix=s3://mybucket/ns/w1/",
			"--worker-namespace=ns", "--worker-name=w1",
			"--endpoint=" + srv.URL,
			"--creds-file=" + credsPath,
			"--allow-http-bucket-endpoints=true",
			"--s3-addressing-style=path",
		})
		if code != stagercontract.ExitOK {
			t.Fatalf("path purge code=%d stderr=%q", code, errStr)
		}
		if outStr != "purged bucket=mybucket deleted=1 pages=1\n" {
			t.Fatalf("stdout = %q", outStr)
		}
		if strings.Contains(outStr+errStr+procStr, canary) {
			t.Fatalf("canary leaked: out=%q err=%q proc=%q", outStr, errStr, procStr)
		}
	})
}
