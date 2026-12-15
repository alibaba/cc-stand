package bridge

import "testing"

func TestExtractReplyContent(t *testing.T) {
	tests := []struct {
		name string
		item InboxItem
		want string
	}{
		{
			name: "reply_draft takes priority",
			item: InboxItem{
				ReplyDraft:      "reply draft text",
				ExecutionResult: "execution result",
				Decision:        &Decision{ReplyDraft: "decision draft"},
			},
			want: "reply draft text",
		},
		{
			name: "decision reply_draft when no reply_draft",
			item: InboxItem{
				Decision:        &Decision{ReplyDraft: "decision draft"},
				ExecutionResult: "execution result",
			},
			want: "decision draft",
		},
		{
			name: "execution_result when no drafts",
			item: InboxItem{
				ExecutionResult: "execution result",
			},
			want: "execution result",
		},
		{
			name: "last event content as fallback",
			item: InboxItem{
				Events: []EventRecord{
					{Content: "first event"},
					{Content: ""},
					{Content: "last event"},
				},
			},
			want: "last event",
		},
		{
			name: "empty when no content",
			item: InboxItem{},
			want: "",
		},
		{
			name: "skips empty event content",
			item: InboxItem{
				Events: []EventRecord{
					{Content: "first"},
					{Content: ""},
				},
			},
			want: "first",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.item.ExtractReplyContent()
			if got != tt.want {
				t.Errorf("ExtractReplyContent() = %q, want %q", got, tt.want)
			}
		})
	}
}
