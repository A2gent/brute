package antigravitycli

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/A2gent/brute/internal/llm"
)

var imageExtensions = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// WHY: agy accepts only text, both in --print and in stream-json input, but its
// file viewing tool reads images, so attachments are handed over as local files.
func stageImages(messages []llm.Message) ([]llm.Message, func(), error) {
	dir := ""
	cleanup := func() {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
	}
	staged := append([]llm.Message(nil), messages...)
	count := 0
	for i, msg := range staged {
		if len(msg.Images) == 0 {
			continue
		}
		lines := make([]string, 0, len(msg.Images)+1)
		if content := strings.TrimSpace(msg.Content); content != "" {
			lines = append(lines, content)
		}
		for _, img := range msg.Images {
			label := firstNonEmpty(img.Name, img.MediaType, "inline image")
			mediaType, data := inlineImageData(img)
			if data == "" {
				if url := strings.TrimSpace(img.URL); url != "" && !strings.HasPrefix(url, "data:") {
					lines = append(lines, "[Image attachment: "+label+" at URL "+url+"]")
				} else {
					lines = append(lines, "[Image attachment unavailable: "+label+"]")
				}
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(data)
			extension, supported := imageExtensions[mediaType]
			if err != nil || !supported {
				lines = append(lines, "[Image attachment unavailable: "+label+"]")
				continue
			}
			if dir == "" {
				if dir, err = os.MkdirTemp("", "a2gent-agy-images-"); err != nil {
					return nil, cleanup, fmt.Errorf("failed to create Antigravity image directory: %w", err)
				}
			}
			count++
			path := filepath.Join(dir, fmt.Sprintf("image-%d%s", count, extension))
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				cleanup()
				return nil, func() {}, fmt.Errorf("failed to save image attachment for Antigravity: %w", err)
			}
			lines = append(lines, "[Image attachment: "+label+" saved at "+path+" - open it with your file viewing tool before answering about it]")
		}
		staged[i].Content = strings.Join(lines, "\n")
		staged[i].Images = nil
	}
	return staged, cleanup, nil
}

func inlineImageData(img llm.Image) (string, string) {
	mediaType, data := strings.TrimSpace(img.MediaType), strings.TrimSpace(img.DataBase64)
	if data == "" {
		if prefix, payload, found := strings.Cut(strings.TrimSpace(img.URL), ";base64,"); found && strings.HasPrefix(prefix, "data:") {
			mediaType, data = strings.TrimPrefix(prefix, "data:"), payload
		}
	}
	return strings.ToLower(mediaType), data
}
