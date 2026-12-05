package filepayload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

type content struct {
	data  []byte
	opens int
}

func (c *content) Put(context.Context, models.ArtifactContentWrite) (models.ArtifactStoredContent, error) {
	return models.ArtifactStoredContent{}, nil
}

func (c *content) Open(context.Context, models.Scope, string) (io.ReadCloser, error) {
	c.opens++
	return io.NopCloser(bytes.NewReader(c.data)), nil
}

type linkingContent struct {
	content
	ttl time.Duration
}

func (c *linkingContent) PresignOpen(_ context.Context, scope models.Scope, ref string, ttl time.Duration) (string, error) {
	c.ttl = ttl
	return "https://store.example/" + scope.ID + "/" + ref, nil
}

var scope = models.Scope{Kind: "tenant", ID: "7"}

func artifact(data []byte, size int64) *models.Artifact {
	return &models.Artifact{ID: "a", Version: 1, Name: "chart.png", MediaType: "image/png", ContentRef: "ref-1",
		SizeBytes: size, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}
}

func TestFromArtifactSendsSmallFilesInline(t *testing.T) {
	data := []byte("png bytes")
	store := &linkingContent{content: content{data: data}}
	file, err := FromArtifact(t.Context(), store, scope, artifact(data, int64(len(data))))
	if err != nil || !bytes.Equal(file.Data, data) || file.URL != "" || file.SizeBytes != int64(len(data)) ||
		file.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(data)) || file.Name != "chart.png" || file.MediaType != "image/png" {
		t.Fatalf("file = %#v, %v", file, err)
	}
}

func TestFromArtifactRefusesTamperedBytes(t *testing.T) {
	data := []byte("png bytes")
	store := &content{data: []byte("tampered!")}
	if _, err := FromArtifact(t.Context(), store, scope, artifact(data, int64(len(data)))); err == nil || !strings.Contains(err.Error(), "chart.png") {
		t.Fatalf("err = %v", err)
	}
}

func TestFromArtifactLinksLargeFiles(t *testing.T) {
	store := &linkingContent{}
	before := time.Now()
	file, err := FromArtifact(t.Context(), store, scope, artifact(nil, MaximumInlineBytes+1))
	if err != nil || file.Data != nil || file.URL != "https://store.example/7/ref-1" || store.ttl != LinkTTL || store.opens != 0 ||
		file.ExpiresAt.Before(before.Add(LinkTTL)) || file.SizeBytes != MaximumInlineBytes+1 {
		t.Fatalf("file = %#v, %v", file, err)
	}
}

func TestFromArtifactSaysWhenALargeFileCannotBeLinked(t *testing.T) {
	_, err := FromArtifact(t.Context(), &content{}, scope, artifact(nil, 150<<20))
	if err == nil || !strings.Contains(err.Error(), "chart.png is 150 MB") {
		t.Fatalf("err = %v", err)
	}
}
