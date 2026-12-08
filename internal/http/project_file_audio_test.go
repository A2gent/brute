package http

import "testing"

func TestProjectAudioFilesArePreviewOnly(t *testing.T) {
	cases := map[string]string{
		"sounds/hit.mp3":  "audio/mpeg",
		"sounds/hit.WAV":  "audio/wav",
		"sounds/hit.ogg":  "audio/ogg",
		"sounds/hit.opus": "audio/ogg",
		"sounds/hit.m4a":  "audio/mp4",
		"sounds/hit.aac":  "audio/aac",
		"sounds/hit.flac": "audio/flac",
	}
	for name, wantType := range cases {
		if !isProjectRawPreviewFile(name) {
			t.Errorf("%s should be raw previewable", name)
		}
		if isProjectEditableFile(name) {
			t.Errorf("%s should not be editable as text", name)
		}
		if got := projectRawPreviewContentType(name); got != wantType {
			t.Errorf("%s content type = %q, want %q", name, got, wantType)
		}
	}
}
