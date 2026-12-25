package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	platformapi "github.com/alibaba/cc-stand/platform"
)

const (
	consoleMaxImages       = 6
	consoleMaxImageBytes   = 10 << 20
	consoleMaxContentBytes = 64 << 10
	consoleMaxBodyBytes    = consoleMaxImages*consoleMaxImageBytes + consoleMaxContentBytes + (64 << 10)
)

type consoleSubmission struct {
	Target      *consoleTarget           `json:"target,omitempty"`
	ContextIDs  []string                 `json:"context_message_ids,omitempty"`
	Content     string                   `json:"content"`
	Attachments []platformapi.Attachment `json:"-"`
	directory   string
}

// json.Decoder normally accepts duplicate and case-insensitive object keys.
// A second target (or a literal null) must never silently change the recipient.
func decodeConsoleObject(data []byte, fields map[string]any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return errors.New("需要 JSON 对象")
	}
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return err
		}
		key, _ := name.(string)
		field, ok := fields[key]
		if !ok {
			return errors.New("未知或重复字段")
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil || string(raw) == "null" {
			return errors.New("字段无效")
		}
		if err := json.Unmarshal(raw, field); err != nil {
			return err
		}
		delete(fields, key)
	}
	_, err := d.Token()
	return err
}

func (t *consoleTarget) UnmarshalJSON(data []byte) error {
	return decodeConsoleObject(data, map[string]any{
		"cc_id": &t.CCID, "stand_id": &t.StandID, "binding_version": &t.Version, "task_id": &t.TaskID,
	})
}

func (input *consoleSubmission) UnmarshalJSON(data []byte) error {
	return decodeConsoleObject(data, map[string]any{
		"content": &input.Content, "target": &input.Target, "context_message_ids": &input.ContextIDs,
	})
}

func (input consoleSubmission) cleanup() {
	if input.directory != "" {
		_ = os.RemoveAll(input.directory)
	}
}

// Files are staged inside this request, then owned by the durable inbox record.
// There is no public upload token or client-supplied local path to resolve.
func (s *Server) readConsoleSubmission(w http.ResponseWriter, r *http.Request) (input consoleSubmission, err error) {
	defer func() {
		if err != nil {
			input.cleanup()
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				err = httpError{status: http.StatusRequestEntityTooLarge, msg: "图片上传超过大小限制"}
			}
		}
	}()
	mediaType, _, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if parseErr != nil && r.Header.Get("Content-Type") != "" {
		return input, httpError{status: http.StatusBadRequest, msg: "无效的上传格式"}
	}
	if mediaType != "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, consoleMaxContentBytes+(8<<10))
		decoder := json.NewDecoder(r.Body)
		if err = decoder.Decode(&input); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return input, err
			}
			return input, httpError{status: http.StatusBadRequest, msg: "无效的消息内容"}
		}
		if err = decoder.Decode(new(any)); err != io.EOF {
			return input, httpError{status: http.StatusBadRequest, msg: "消息内容包含多余数据"}
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, consoleMaxBodyBytes)
		reader, readErr := r.MultipartReader()
		if readErr != nil {
			return input, httpError{status: http.StatusBadRequest, msg: "无效的图片上传"}
		}
		contentSeen := false
		for {
			if err = r.Context().Err(); err != nil {
				return input, err
			}
			part, partErr := reader.NextPart()
			if partErr == io.EOF {
				break
			}
			if partErr != nil {
				return input, fmt.Errorf("读取图片上传失败: %w", partErr)
			}
			switch part.FormName() {
			case "target", "context_message_ids":
				if part.FileName() != "" {
					return input, httpError{status: 400, msg: "交办目标格式无效"}
				}
				data, err := io.ReadAll(io.LimitReader(part, 4097))
				if err != nil || len(data) > 4096 {
					return input, httpError{status: 400, msg: "交办目标过长"}
				}
				if part.FormName() == "target" {
					if input.Target != nil || json.Unmarshal(data, &input.Target) != nil || input.Target == nil {
						return input, httpError{status: 400, msg: "交办目标无效或重复"}
					}
				} else if input.ContextIDs != nil || json.Unmarshal(data, &input.ContextIDs) != nil || input.ContextIDs == nil {
					return input, httpError{status: 400, msg: "引用消息无效或重复"}
				}
				_ = part.Close()
			case "content":
				if contentSeen || part.FileName() != "" {
					return input, httpError{status: http.StatusBadRequest, msg: "消息文字只能提交一次"}
				}
				data, readErr := io.ReadAll(io.LimitReader(part, consoleMaxContentBytes+1))
				if readErr != nil {
					return input, readErr
				}
				if len(data) > consoleMaxContentBytes {
					return input, httpError{status: http.StatusRequestEntityTooLarge, msg: "消息文字过长"}
				}
				_ = part.Close()
				input.Content = string(data)
				contentSeen = true
			case "images":
				if part.FileName() == "" || len(input.Attachments) >= consoleMaxImages {
					return input, httpError{status: http.StatusBadRequest, msg: "每次最多上传 6 张图片"}
				}
				data, readErr := io.ReadAll(io.LimitReader(part, consoleMaxImageBytes+1))
				if readErr != nil {
					return input, readErr
				}
				if len(data) > consoleMaxImageBytes {
					return input, httpError{status: http.StatusRequestEntityTooLarge, msg: "每张图片不能超过 10 MiB"}
				}
				_ = part.Close()
				imageMime := http.DetectContentType(data)
				extension := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[imageMime]
				if extension == "" {
					return input, httpError{status: http.StatusBadRequest, msg: "请选择 PNG、JPEG、GIF 或 WebP 图片"}
				}
				if input.directory == "" {
					root := filepath.Join(s.configSnapshot().Runtime.DataDir, "attachments", "console")
					if err = os.MkdirAll(root, 0700); err != nil {
						return input, fmt.Errorf("创建图片目录失败: %w", err)
					}
					if input.directory, err = os.MkdirTemp(root, "upload-"); err != nil {
						return input, fmt.Errorf("创建图片暂存目录失败: %w", err)
					}
				}
				path, pathErr := filepath.Abs(filepath.Join(input.directory, fmt.Sprintf("image_%d%s", len(input.Attachments)+1, extension)))
				if pathErr != nil {
					return input, pathErr
				}
				if err = os.WriteFile(path, data, 0600); err != nil {
					return input, fmt.Errorf("保存图片失败: %w", err)
				}
				name := filepath.Base(strings.ReplaceAll(part.FileName(), "\\", "/"))
				name = strings.Map(func(r rune) rune {
					if unicode.IsControl(r) {
						return -1
					}
					return r
				}, name)
				if name == "" || name == "." || len(name) > 255 {
					name = filepath.Base(path)
				}
				input.Attachments = append(input.Attachments, platformapi.Attachment{Kind: "image", Type: imageMime, LocalPath: path, FileName: name, MimeType: imageMime})
			default:
				return input, httpError{status: http.StatusBadRequest, msg: "不支持的上传字段"}
			}
			if len(input.Content) > consoleMaxContentBytes {
				return input, httpError{status: http.StatusRequestEntityTooLarge, msg: "消息文字过长"}
			}
		}
	}
	input.Content = strings.TrimSpace(input.Content)
	if len(input.Content) > consoleMaxContentBytes {
		return input, httpError{status: http.StatusRequestEntityTooLarge, msg: "消息文字过长"}
	}
	if input.Content == "" && len(input.Attachments) == 0 {
		return input, httpError{status: http.StatusBadRequest, msg: "请输入文字或添加图片"}
	}
	return input, nil
}

func (s *Server) handleConsoleSubmission(w http.ResponseWriter, r *http.Request, subscriptionID string, direct bool) (any, error) {
	if _, ok := s.engine.subscription(subscriptionID); !ok {
		return nil, httpError{status: http.StatusNotFound, msg: "订阅不存在"}
	}
	input, err := s.readConsoleSubmission(w, r)
	if err != nil {
		return nil, err
	}
	if err := r.Context().Err(); err != nil {
		input.cleanup()
		return nil, err
	}
	var item *InboxItem
	defer func() {
		if item == nil {
			input.cleanup()
		}
	}()
	if input.Target != nil || input.ContextIDs != nil {
		if direct {
			return nil, httpError{status: 400, msg: "请先移除 Stand 收件人再直发"}
		}
		item, err = s.engine.targetedConsoleRound(r.Context(), subscriptionID, input)
		return item, err
	}
	if direct {
		item, err = s.engine.DirectSend(r.Context(), subscriptionID, input.Content, input.Attachments...)
		if err != nil && item != nil && len(input.Attachments) > 0 {
			return nil, httpError{status: http.StatusConflict, body: map[string]any{
				"error": "直发未全部完成，请在原发送记录中核对，勿重复提交整组图片", "accepted": true, "item_id": item.ID,
			}}
		}
	} else {
		item, err = s.engine.StartConsoleInstruction(r.Context(), subscriptionID, input.Content, input.Attachments...)
	}
	return item, err
}
