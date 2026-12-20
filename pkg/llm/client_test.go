package llm

import (
	"compress/gzip"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGatewayGrantExpiryReadsTheClaim(t *testing.T) {
	expires := time.Unix(1900000000, 0)
	token := "agw." + strings.Join([]string{"e30", base64.RawURLEncoding.EncodeToString([]byte(`{"exp":1900000000}`)), "sig"}, ".")
	if got, ok := GatewayGrantExpiry(token); !ok || !got.Equal(expires) {
		t.Fatalf("expiry = %v %v", got, ok)
	}
	if _, ok := GatewayGrantExpiry("sk-plain"); ok {
		t.Fatal("a plain key has no expiry")
	}
}

func TestGzipTransportSendsTheBodyGzipped(t *testing.T) {
	body := strings.Repeat(`{"type":"input_text","text":"the run's history"},`, 2000)
	var got []byte
	var encoding string
	var length int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoding, length = r.Header.Get("Content-Encoding"), r.ContentLength
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Errorf("body is not gzip: %v", err)
			return
		}
		got, _ = io.ReadAll(reader)
	}))
	defer server.Close()
	client := gatewayHeaderClient(server.Client(), true)
	response, err := client.Post(server.URL, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if encoding != "gzip" || string(got) != body {
		t.Fatalf("encoding %q, body decoded equal: %v", encoding, string(got) == body)
	}
	if length <= 0 || length >= int64(len(body))/10 {
		t.Fatalf("sent %d bytes for a %d byte body", length, len(body))
	}
}

func TestGatewayHeaderClientLeavesBodiesAloneWithoutGzip(t *testing.T) {
	var encoding string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		encoding = r.Header.Get("Content-Encoding")
	}))
	defer server.Close()
	response, err := gatewayHeaderClient(server.Client(), false).Post(server.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if encoding != "" {
		t.Fatalf("encoding %q without gzip", encoding)
	}
}
