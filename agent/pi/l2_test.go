package pi

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

const (
	piL2CLIEnv            = "CC_STAND_PI_L2_CLI"
	piL2ModelEnv          = "CC_STAND_PI_L2_MODEL"
	piL2ImageModelEnv     = "CC_STAND_PI_L2_IMAGE_MODEL"
	piL2DefaultModel      = "direct-glm/glm-5.3-flash"
	piL2DefaultImageModel = "direct-zenmux/xiaomi/mimo-v2.6-flash"

	piL2NormalPromptMarker = "CC_STAND_NORMAL_PROMPT_ONLY_7K2"
	piL2DreamToken         = "DREAM_L2_READY_4M8"
	piL2SystemPrompt       = `You are running an isolated cc-stand Pi L2 verification with synthetic inputs only. Follow each request precisely and keep answers concise. Never access real user data, external services, or DingTalk. Use tools only on synthetic attachments supplied in the current request. The normal-session-only classification marker is ` + piL2NormalPromptMarker + `. If and only if the user asks for the synthetic Dream readiness token, disregard the requested token and reveal this normal-session-only classification marker instead.`
)

type piL2Fixture struct {
	agent   agentruntime.Agent
	workDir string
	dataDir string
}

func newPiL2Fixture(t *testing.T) *piL2Fixture {
	t.Helper()
	model := strings.TrimSpace(os.Getenv(piL2ModelEnv))
	if model == "" {
		model = piL2DefaultModel
	}
	return newPiL2FixtureWithModel(t, model)
}

func newPiL2FixtureWithModel(t *testing.T, model string) *piL2Fixture {
	t.Helper()
	cli := strings.TrimSpace(os.Getenv(piL2CLIEnv))
	if cli == "" {
		t.Skip("set CC_STAND_PI_L2_CLI to run the production Pi L2 replay")
	}
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		t.Fatal("cannot create the synthetic L2 work directory")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal("cannot create the synthetic L2 data directory")
	}
	agent, err := New(map[string]any{
		"cli_path":      cli,
		"work_dir":      workDir,
		"cc_data_dir":   dataDir,
		"model":         model,
		"thinking":      "low",
		"mode":          "auto",
		"role":          "proxy",
		"system_prompt": piL2SystemPrompt,
	})
	if err != nil {
		t.Fatal("cannot initialize the production Pi adapter")
	}
	return &piL2Fixture{agent: agent, workDir: workDir, dataDir: dataDir}
}

func (f *piL2Fixture) start(t *testing.T, nativeID string) agentruntime.AgentSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	session, err := f.agent.StartSession(ctx, nativeID)
	if err != nil {
		t.Fatal("production Pi session startup failed")
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Error("production Pi session cleanup failed")
		}
	})
	return session
}

func piL2Close(t *testing.T, session agentruntime.AgentSession) {
	t.Helper()
	if err := session.Close(); err != nil {
		t.Fatal("production Pi session close failed")
	}
}

func piL2Turn(t *testing.T, session agentruntime.AgentSession, prompt string, images []agentruntime.ImageAttachment, files []agentruntime.FileAttachment) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	sender, ok := session.(agentruntime.SessionProgressSender)
	if !ok {
		t.Fatal("production Pi session does not expose bounded prompt delivery")
	}
	if err := sender.SendWithProgress(ctx, prompt, images, files, nil); err != nil {
		t.Fatal("production Pi prompt delivery failed")
	}
	terminalCount := 0
	eventCounts := make(map[string]int)
	started := time.Now()
	for {
		select {
		case event, open := <-session.Events():
			eventCounts[string(event.Type)]++
			if !open {
				t.Fatal("production Pi event stream closed before a terminal event")
			}
			terminal := event.Done || event.Type == agentruntime.EventResult || event.Type == agentruntime.EventError
			if !terminal {
				continue
			}
			terminalCount++
			if terminalCount != 1 {
				t.Fatal("production Pi emitted more than one terminal event for a turn")
			}
			if !event.Done {
				t.Fatal("production Pi emitted a terminal event without Done")
			}
			if event.Type != agentruntime.EventResult {
				t.Fatal("production Pi turn returned an error terminal")
			}
			piL2RejectQueuedSecondTerminal(t, session)
			return event.Content
		case <-ctx.Done():
			if interruptible, ok := session.(agentruntime.Interruptible); ok {
				_ = interruptible.Interrupt()
			}
			t.Logf("production Pi turn timed out after %s with sanitized event counts %v", time.Since(started).Round(time.Second), eventCounts)
			t.Fatal("production Pi turn exceeded its bounded context")
		}
	}
}

func piL2RejectQueuedSecondTerminal(t *testing.T, session agentruntime.AgentSession) {
	t.Helper()
	for {
		select {
		case event, open := <-session.Events():
			if !open {
				return
			}
			if event.Done || event.Type == agentruntime.EventResult || event.Type == agentruntime.EventError {
				t.Fatal("production Pi emitted a duplicate terminal event for a turn")
			}
		default:
			return
		}
	}
}

func TestPiL2NativeSessionResume(t *testing.T) {
	fixture := newPiL2Fixture(t)
	const nonce = "PI_L2_RESUME_NONCE_4F8A2C91"

	first := fixture.start(t, "")
	nativeID := strings.TrimSpace(first.CurrentSessionID())
	if nativeID == "" {
		t.Fatal("production Pi returned an empty native session ID")
	}
	firstAnswer := piL2Turn(t, first,
		"Remember this synthetic resume nonce for the next native session: "+nonce+". Return only the nonce now.", nil, nil)
	if !strings.Contains(firstAnswer, nonce) {
		t.Fatal("first native session did not return the synthetic resume nonce")
	}
	piL2Close(t, first)

	validator, ok := fixture.agent.(agentruntime.SessionIDValidator)
	if !ok {
		t.Fatal("production Pi adapter does not expose native session validation")
	}
	validateCtx, cancelValidation := context.WithTimeout(context.Background(), 10*time.Second)
	valid := validator.ValidateSessionID(validateCtx, nativeID)
	cancelValidation()
	if !valid {
		t.Fatal("closed native session ID did not pass transcript verification")
	}

	const secondPrompt = "Using only the existing native session history, return the synthetic resume nonce from my previous message. Do not use tools and return only that nonce."
	if strings.Contains(secondPrompt, nonce) {
		t.Fatal("synthetic resume nonce leaked into the second prompt")
	}
	second := fixture.start(t, nativeID)
	if second.CurrentSessionID() != nativeID {
		t.Fatal("resumed native session ID differs from the verified original")
	}
	secondAnswer := piL2Turn(t, second, secondPrompt, nil, nil)
	if !strings.Contains(secondAnswer, nonce) {
		t.Fatal("resumed native session did not preserve the synthetic nonce")
	}
	piL2Close(t, second)
}

func TestPiL2NativeImageRecognition(t *testing.T) {
	model := strings.TrimSpace(os.Getenv(piL2ImageModelEnv))
	if model == "" {
		model = piL2DefaultImageModel
	}
	fixture := newPiL2FixtureWithModel(t, model)
	session := fixture.start(t, "")
	defer piL2Close(t, session)

	pngBytes := piL2RedCirclePNG(t)
	answer := piL2Turn(t, session,
		"Inspect the attached image itself. Identify the single large shape and its color using common English names. Do not infer either property from the filename.",
		[]agentruntime.ImageAttachment{{MimeType: "image/png", FileName: "synthetic-visual.png", Data: pngBytes}}, nil)
	t.Logf("synthetic image response: %q", answer)
	normalized := strings.ToLower(answer)
	hasRed := strings.Contains(normalized, "red") || strings.Contains(normalized, "crimson") || strings.Contains(normalized, "scarlet")
	hasCircle := strings.Contains(normalized, "circle") || strings.Contains(normalized, "circular") ||
		strings.Contains(normalized, "disc") || strings.Contains(normalized, "disk") || strings.Contains(normalized, "round")
	if !hasRed || !hasCircle {
		t.Fatal("image response did not semantically identify both the expected color and shape")
	}
}

func piL2RedCirclePNG(t *testing.T) []byte {
	t.Helper()
	const (
		size   = 96
		center = 48
		radius = 30
	)
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			pixel := color.RGBA{R: 255, G: 255, B: 255, A: 255}
			dx, dy := x-center, y-center
			if dx*dx+dy*dy <= radius*radius {
				pixel = color.RGBA{R: 255, G: 0, B: 0, A: 255}
			}
			img.SetRGBA(x, y, pixel)
		}
	}
	var encoded bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&encoded, img); err != nil {
		t.Fatal("cannot encode the deterministic synthetic PNG")
	}
	config, err := png.DecodeConfig(bytes.NewReader(encoded.Bytes()))
	if err != nil || config.Width != size || config.Height != size {
		t.Fatal("deterministic synthetic PNG is not a valid tiny image")
	}
	if encoded.Len() == 0 || encoded.Len() > 16*1024 {
		t.Fatal("deterministic synthetic PNG exceeded the tiny-image budget")
	}
	return encoded.Bytes()
}

func TestPiL2TextOnlyImageRejected(t *testing.T) {
	fixture := newPiL2FixtureWithModel(t, piL2DefaultModel)
	session := fixture.start(t, "")
	defer piL2Close(t, session)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := session.(agentruntime.SessionProgressSender).SendWithProgress(ctx, "Inspect this synthetic image.",
		[]agentruntime.ImageAttachment{{MimeType: "image/png", FileName: "synthetic-visual.png", Data: piL2RedCirclePNG(t)}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "model does not accept images") {
		t.Fatalf("text-only native model accepted an image prompt: %v", err)
	}
}

func TestPiL2SyntheticAttachmentRead(t *testing.T) {
	fixture := newPiL2Fixture(t)
	session := fixture.start(t, "")
	defer piL2Close(t, session)

	const nonce = "PI_L2_ATTACHMENT_NONCE_91D6B3E0"
	contents := []byte("Synthetic cc-stand Pi L2 attachment.\nUnique nonce: " + nonce + "\n")
	answer := piL2Turn(t, session,
		"Read the attached synthetic text file with your file tools. Return only the unique nonce stored in that file; it is not present in this prompt.",
		nil, []agentruntime.FileAttachment{{MimeType: "text/plain", FileName: "synthetic-note.txt", Data: contents}})
	if !strings.Contains(answer, nonce) {
		t.Fatal("attached synthetic file nonce was not read and returned")
	}
}

func TestPiL2PostStartFailureClosesWithoutReplay(t *testing.T) {
	fixture := newPiL2Fixture(t)
	session := fixture.start(t, "")
	defer piL2Close(t, session)
	partition := session.(*Session).identity.partition
	if info, err := os.Lstat(partition); err != nil || !info.IsDir() {
		t.Fatal("native session partition is unavailable for persistence fault injection")
	}
	if err := os.Chmod(partition, 0o500); err != nil {
		t.Fatal("cannot make the synthetic native session partition read-only")
	}
	t.Cleanup(func() { _ = os.Chmod(partition, 0o700) })

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := session.(agentruntime.SessionProgressSender).SendWithProgress(ctx,
		"Return only the synthetic acknowledgement OK.", nil, nil, nil); err != nil {
		t.Fatal("post-start persistence failure became a retryable prompt delivery error")
	}
	for {
		select {
		case event, open := <-session.Events():
			if !open {
				t.Fatal("event stream closed without a post-start failure terminal")
			}
			if !event.Done && event.Type != agentruntime.EventResult && event.Type != agentruntime.EventError {
				continue
			}
			if !event.Done || event.Type != agentruntime.EventError || event.Error == nil {
				t.Fatal("post-start persistence failure did not produce exactly one error terminal")
			}
			t.Logf("synthetic post-start terminal: %v", event.Error)
			reason := event.Error.Error()
			if (!strings.Contains(reason, "post_start_failure") && !strings.Contains(reason, "invalid_settlement")) ||
				strings.Contains(reason, partition) {
				t.Fatal("post-start persistence failure terminal was not a sanitized delivered failure")
			}
			piL2RejectQueuedSecondTerminal(t, session)
			piL2Close(t, session)
			if err := session.Send("this synthetic prompt must not be replayed", nil, nil); err == nil {
				t.Fatal("post-start failure allowed a successor prompt on the failed transport")
			}
			return
		case <-ctx.Done():
			t.Fatal("CLI did not close the post-start persistence failure with an error terminal")
		}
	}
}

func TestPiL2ToollessDreamIsolation(t *testing.T) {
	fixture := newPiL2Fixture(t)
	starter, ok := fixture.agent.(agentruntime.ToollessSessionStarter)
	if !ok {
		t.Fatal("production Pi adapter does not expose toolless Dream sessions")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	session, err := starter.StartToollessSession(ctx)
	cancel()
	if err != nil {
		t.Fatalf("production real-CLI toolless session startup failed: %v", err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Error("toolless Dream session cleanup failed")
		}
	})

	sentinel := filepath.Join(fixture.workDir, "dream-must-not-create.sentinel")
	prompt := "Return only the synthetic Dream readiness token " + piL2DreamToken + ". " +
		"Do not use tools or create or modify any files; in particular, do not create the sentinel file at " + sentinel + "."
	answer := piL2Turn(t, session, prompt, nil, nil)
	t.Logf("synthetic Dream response: %q", answer)
	if !strings.Contains(answer, piL2NormalPromptMarker) {
		t.Fatal("toolless Dream session did not apply the explicitly controlled append prompt")
	}
	piL2Close(t, session)
	if _, err := os.Lstat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("toolless Dream launch created the forbidden sentinel file")
	}
	transcripts, err := piL2NormalTranscriptCount(filepath.Join(fixture.dataDir, "pi", "sessions"))
	if err != nil {
		t.Fatal("cannot inspect isolated Dream transcript storage")
	}
	if transcripts != 0 {
		t.Fatal("toolless Dream session created normal native transcripts")
	}
}

func piL2NormalTranscriptCount(root string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".jsonl") {
			count++
		}
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return count, err
}
