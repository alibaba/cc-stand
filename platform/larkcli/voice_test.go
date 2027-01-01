package larkcli

import "testing"

func TestVoiceNative(t *testing.T) {
	text, files, _ := (&Adapter{}).renderContent(feishuMessage{MsgType: "audio", Content: `{"file_key":"clip", "duration":8000, "transText":" hello "}`})
	if text != "[语音]" || len(files) != 1 || files[0].ResourceID != "clip" || files[0].DurationMS != 8000 || files[0].Transcript != "hello" {
		t.Fatal("audio clip")
	}
}
