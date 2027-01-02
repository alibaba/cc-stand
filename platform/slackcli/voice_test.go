package slackcli

import "testing"

func TestVoiceNative(t *testing.T) {
	a := (&Adapter{}).attachment(fileInfo{Mimetype: "audio/ogg", ID: "F123", Duration: 5100, Transcription: map[string]any{"text": " hello "}})
	if a.Kind != "audio" || a.ResourceID != "F123" || a.DurationMS != 5100 || a.Transcript != "hello" {
		t.Fatal("audio clip")
	}
}
