// Package filepayload is how a file travels to a Skill: its bytes inline in
// the request when small enough, otherwise a short-lived link the Skill
// streams the bytes from. Either way the Skill checks the bytes it reads
// against the file's size and digest.
package filepayload

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/axiom-studio/openseal/pkg/models"
)

// MaximumInlineBytes is the largest file sent inline. Inline bytes ride in
// the Skill call, which holds them in memory end to end (base64 in JSON to
// Atlas, then one gRPC message), so a larger file goes as a link the Skill
// streams instead. It matches fileinput.MaximumBytes, the largest file a
// Skill is otherwise handed.
const MaximumInlineBytes = 100 << 20

// LinkTTL is how long a Skill has to stream a file it was handed as a link.
const LinkTTL = 30 * time.Minute

// File is one file sent to a Skill. Exactly one of Data or URL is set.
type File struct {
	Name      string `json:"name"`
	MediaType string `json:"mediaType,omitempty"`
	SizeBytes int64  `json:"sizeBytes"`
	// Digest is "sha256:" and the hex SHA-256 of the bytes.
	Digest string `json:"digest"`
	Data   []byte `json:"data,omitempty"`
	// URL serves the bytes until ExpiresAt.
	URL       string    `json:"url,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
}

// Linker is a content store that links to stored bytes directly, the link a
// Skill is handed for a `type: file` input.
type Linker interface {
	PresignOpen(ctx context.Context, scope models.Scope, contentRef string, ttl time.Duration) (string, error)
}

// FromArtifact is artifact's stored bytes as a File: inline up to
// MaximumInlineBytes, a link from content otherwise.
func FromArtifact(ctx context.Context, content models.ArtifactContentStore, scope models.Scope, artifact *models.Artifact) (File, error) {
	if content == nil || artifact == nil {
		return File{}, errors.New("file content is unavailable")
	}
	file := File{Name: artifact.Name, MediaType: artifact.MediaType, SizeBytes: artifact.SizeBytes, Digest: artifact.Digest}
	if artifact.SizeBytes <= 0 {
		return File{}, fmt.Errorf("%s is empty", artifact.Name)
	}
	if artifact.SizeBytes <= MaximumInlineBytes {
		data, err := read(ctx, content, scope, artifact)
		if err != nil {
			return File{}, err
		}
		file.Data = data
		return file, nil
	}
	linker, ok := content.(Linker)
	if !ok {
		return File{}, fmt.Errorf("%s is %d MB; files over %d MB are sent as links, which this file store cannot make",
			artifact.Name, (artifact.SizeBytes+(1<<20)-1)>>20, MaximumInlineBytes>>20)
	}
	expires := time.Now().Add(LinkTTL)
	link, err := linker.PresignOpen(ctx, scope, artifact.ContentRef, LinkTTL)
	if err != nil || link == "" {
		return File{}, fmt.Errorf("a download link for %s could not be made", artifact.Name)
	}
	file.URL, file.ExpiresAt = link, expires
	return file, nil
}

// read is artifact's whole stored content, checked against its recorded
// size and digest.
func read(ctx context.Context, content models.ArtifactContentStore, scope models.Scope, artifact *models.Artifact) ([]byte, error) {
	reader, err := content.Open(ctx, scope, artifact.ContentRef)
	if err != nil {
		return nil, fmt.Errorf("%s could not be read", artifact.Name)
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, artifact.SizeBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s could not be read", artifact.Name)
	}
	if int64(len(data)) != artifact.SizeBytes || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != artifact.Digest {
		return nil, fmt.Errorf("%s does not match its recorded size and digest", artifact.Name)
	}
	return data, nil
}
