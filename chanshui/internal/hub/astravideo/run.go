package astravideo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type response struct {
	ID         string
	Status     string
	Error      json.RawMessage
	Incomplete struct{ Reason string } `json:"incomplete_details"`
	Output     []json.RawMessage
}

func (s *session) completed(res gateway.ChatRawResult, tokens int) ([]json.RawMessage, error) {
	raw := res.Body
	var event struct {
		Type     string
		Response json.RawMessage
	}
	if len(res.SSEData) > 0 {
		// PostChatRaw already parses SSE and stops at its terminal frame.
		if json.Unmarshal([]byte(res.SSEData[len(res.SSEData)-1]), &event) != nil ||
			(event.Type != "response.completed" && event.Type != "response.incomplete") {
			return nil, errors.New("上游响应流缺少完整结束事件")
		}
		raw = event.Response
	}
	var r response
	if json.Unmarshal(raw, &r) != nil || r.Error != nil && string(r.Error) != "null" {
		return nil, errors.New("上游未返回可核对的完整响应")
	}
	if r.ID != "" {
		s.private = append(s.private, r.ID)
	}
	if event.Type == "response.incomplete" || r.Status == "incomplete" {
		switch reason := strings.TrimSpace(r.Incomplete.Reason); reason {
		case "max_output_tokens", "max_tokens", "length":
			return nil, fmt.Errorf("本轮达到 %d Token 上限，未收到完整回答。请核对输出预算后补测。", tokens)
		case "content_filter":
			return nil, errors.New("上游因内容过滤未完成本轮响应")
		case "":
			return nil, errors.New("上游未完成本轮响应，原因尚未确认")
		default:
			return nil, fmt.Errorf("上游未完成本轮响应，提示为『%s』", s.safe(reason))
		}
	}
	if r.Status != "completed" || len(r.Output) == 0 {
		return nil, errors.New("上游没有返回已完成的输出，原因尚未确认")
	}
	return r.Output, nil
}

type session struct {
	id      string
	key     string
	step    string
	seen    map[string]bool
	private []string
	input   []any
	budget  budget
	Evidence
}

func (s *session) parse(output []json.RawMessage, round int) ([]call, string, error) {
	var calls []call
	var answer strings.Builder
	for i, raw := range output {
		var item struct {
			call
			ID, Role  string
			Encrypted string `json:"encrypted_content"`
			Content   []struct{ Type, Text, Refusal string }
			Summary   []struct{ Text string }
		}
		if json.Unmarshal(raw, &item) != nil {
			return nil, "", errors.New("上游返回的视频工具参数或消息格式无效")
		}
		for _, text := range []string{item.ID, item.CallID, item.Encrypted} {
			if text != "" {
				s.private = append(s.private, text)
			}
		}
		switch item.Type {
		case "reasoning":
			for _, part := range item.Content {
				if part.Text != "" {
					s.private = append(s.private, part.Text)
				}
			}
			for _, part := range item.Summary {
				if part.Text != "" {
					s.private = append(s.private, part.Text)
				}
			}
		case "message":
			if item.Role != "assistant" || item.Status != "" && item.Status != "completed" {
				return nil, "", errors.New("未收到已完成的助手消息")
			}
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					answer.WriteString(part.Text)
				case "refusal":
					return nil, "", fmt.Errorf("上游拒绝回答，提示为『%s』", s.safe(part.Refusal))
				default:
					return nil, "", errors.New("助手消息含有无法核对的输出类型")
				}
			}
		case "video_read_call", "video_metadata_call":
			c := item.call
			record := ReadRecord{Round: round, Type: "metadata", State: "requested"}
			if c.Type == "video_read_call" {
				record.Type, record.Start, record.End = "read", c.Start, c.End
			}
			s.Reads = append(s.Reads, record)
			if c.VideoID != s.id || c.FileID != nil || c.Execution != nil && *c.Execution != "client" || c.Execution == nil && c.Type == "video_metadata_call" {
				return nil, "", errors.New("上游调用与本次短片或客户端读取方式不符")
			}
			if strings.TrimSpace(c.CallID) == "" || s.seen[c.CallID] {
				return nil, "", errors.New("视频工具调用编号为空或重复")
			}
			s.seen[c.CallID] = true
			if c.Type == "video_read_call" && c.Status != "completed" {
				return nil, "", errors.New("视频读取指令尚未完成")
			}
			if err := c.validate(); err != nil {
				return nil, "", err
			}
			if c.Execution == nil {
				var fields map[string]json.RawMessage
				_ = json.Unmarshal(raw, &fields)
				fields["execution"] = json.RawMessage(`"client"`)
				output[i], _ = json.Marshal(fields)
			}
			calls = append(calls, c)
		default:
			return nil, "", errors.New("上游返回了未允许的工具或输出类型")
		}
	}
	return calls, answer.String(), nil
}

func (s *session) appendResults(ctx context.Context, m *movie, output []json.RawMessage, calls []call, from int) error {
	for _, raw := range output {
		if err := s.budget.reserve(len(raw) + 1); err != nil {
			return err
		}
		s.input = append(s.input, raw)
	}
	for i, c := range calls {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.budget.reserve(len(c.CallID) + 256); err != nil {
			return err
		}
		result := map[string]any{"type": c.Type + "_output", "call_id": c.CallID, "execution": "client"}
		if c.Type == "video_metadata_call" {
			result["output"] = map[string]any{"duration_seconds": duration, "width": width, "height": height, "source_fps": 1, "has_audio": true}
		} else {
			media, err := m.read(ctx, &s.budget, &c, &s.Reads[from+i])
			if err != nil {
				return err
			}
			result["output"], result["status"] = media, "completed"
		}
		s.input = append(s.input, result)
	}
	return nil
}

var hidden = regexp.MustCompile(`(?i)(?:https?://|data:|file:|(?:[a-z]:)?[\\/])[^\s"'<>；]*|(?:bearer|api[_-]?key|token|password|secret|session|signature|video_id|call_id|base64)["'\s:=]+[^\s,;；"']+|sk-[\w-]+|[A-Za-z0-9+/_-]{48,}={0,2}`)
var bodyEcho = regexp.MustCompile(`(?i)\{|(?:request[_ ]?body|请求正文|payload|input|reasoning|encrypted_content|cookie|authorization)["'\s]*[:=]\s*`)
var clippedValue = regexp.MustCompile(`[A-Za-z0-9+/_=-]{4,}(?:[”；…]|$)`)

// A relay may append its client restriction after an echoed JSON body.
// Keep the suffix only if we can identify the exact end of the body.
func redactBody(text string) string {
	var out strings.Builder
	for {
		at := bodyEcho.FindStringIndex(text)
		if at == nil {
			return out.String() + text
		}
		out.WriteString(text[:at[0]])
		out.WriteString("[已隐藏]")
		if text[at[0]] == '{' {
			text = text[at[0]:]
		} else {
			text = text[at[1]:]
		}
		if len(text) == 0 || text[0] != '{' && text[0] != '[' {
			return out.String()
		}
		decoder := json.NewDecoder(strings.NewReader(text))
		if decoder.Decode(new(json.RawMessage)) != nil {
			return out.String()
		}
		text = text[decoder.InputOffset():]
	}
}

func (s *session) safe(text string) string {
	if text == "" {
		return ""
	}
	text = gateway.RedactSecret(text, s.key)
	text = redactBody(text)
	// Gateway diagnostics can end in a partial ID or ciphertext, including
	// inside a client restriction or at the end of an earlier attempt.
	text = clippedValue.ReplaceAllStringFunc(text, func(token string) string {
		part := strings.TrimRight(token, "”；…")
		for _, v := range s.private {
			if strings.HasPrefix(v, part) {
				return "[已隐藏]" + token[len(part):]
			}
		}
		return token
	})
	for _, v := range s.private {
		// A provider can assign numeric call IDs such as "1". They are
		// not individual characters to remove from a four-pair answer.
		if len(v) > 2 || text == v {
			text = strings.ReplaceAll(text, v, "[已隐藏]")
		}
	}
	return gateway.Redact(hidden.ReplaceAllString(text, "[已隐藏]"))
}

func (s *session) sent() string {
	frames, sound := false, false
	for _, r := range s.Reads {
		if r.State != "requested" {
			frames = frames || len(r.Frames) > 0
			sound = sound || r.AudioStart != nil
		}
	}
	switch {
	case frames && sound:
		return "已尝试回传画面和声音"
	case frames:
		return "已尝试回传画面，未发送声音"
	case sound:
		return "已尝试回传声音，未发送画面"
	default:
		return "未发送画面和声音"
	}
}

var videoOption = regexp.MustCompile(`\b(?:video_read|input_video_reference)\b|视频读取工具|视频引用`)

func (s *session) requestError(res gateway.ChatRawResult, sendErr error, timeout int) error {
	reason := res.Err
	if sendErr != nil {
		reason = sendErr.Error()
	}
	if reason == "" {
		reason = "上游请求未完成，原因尚未确认"
	}
	reason = s.safe(reason)
	code := "未取得状态码"
	if res.Status > 0 {
		code = fmt.Sprintf("HTTP %d", res.Status)
	}
	if !strings.Contains(reason, code) {
		reason = code + "，" + reason
	}
	// Classify only the final reply. Earlier failures can have different causes.
	last := s.safe(res.Err)
	if res.Status == 0 && last == "" {
		last = reason
	}
	if (res.Status == http.StatusOK || gateway.PermanentRequestError(res.Status)) &&
		res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden &&
		gateway.MatchesRejectedRequestOption(last, videoOption.MatchString) {
		s.Read = "unsupported"
		return fmt.Errorf("上游拒绝视频读取，提示为『%s』。请核对账号是否支持视频工具后补测。", reason)
	}
	if strings.Contains(last, "context deadline exceeded") || strings.Contains(last, "Client.Timeout") {
		return fmt.Errorf("等待超过 %d 秒。%s。请核对超时设置后补测。", timeout, reason)
	}
	return errors.New(reason)
}

func (s *session) diagnostic(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, errMemory):
		return fmt.Errorf("%s%w，已停止后续请求。%s。请核查读取范围和内存设置后补测。", s.step, errMemory, s.sent())
	case ctx.Err() != nil && (!gateway.UsesHubV15RetryPolicy(ctx) || err == nil || errors.Is(err, ctx.Err())):
		reason := "检测已取消"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "已达到任务总时限"
		}
		return fmt.Errorf("%s时%s。%s。请查看任务记录后补测。", s.step, reason, s.sent())
	case err == nil:
		return nil
	case strings.HasSuffix(err.Error(), "补测。"):
		return fmt.Errorf("%s。%s。%w", s.step, s.sent(), err)
	default:
		return fmt.Errorf("%s时，%w。%s。请核查上游记录后补测。", s.step, err, s.sent())
	}
}

// Run uses one independent gateway retry scope per causal video round.
func Run(ctx context.Context, g gateway.Client, model string, ch Challenge, timeoutSeconds, maxOutputTokens, memoryLimitMiB int) (string, Evidence, error) {
	s := session{
		Evidence: Evidence{Read: "unknown", Joint: "unknown", Reads: []ReadRecord{}},
		key:      g.Key, step: "准备视频问题", seen: map[string]bool{},
	}
	m, err := openMovie(ch)
	if err != nil {
		return "", s.Evidence, err
	}
	if g.ProtocolFor(model) != "responses" {
		return "", s.Evidence, errors.New("视频专项需要 Responses，请核对检测设置后再选。没有发送视频。")
	}
	var token [16]byte
	rand.Read(token[:])
	s.id = hex.EncodeToString(token[:])
	s.private = []string{s.id, ch.SHA256, ch.Prompt}
	if observer := g.AfterCall; observer != nil {
		// A client restriction can also be displayed on other items.
		g.AfterCall = func(ctx context.Context, q gateway.CallRequest, m gateway.Metrics, err error) error {
			m.Err = s.safe(m.Err)
			if err != nil {
				err = errors.New(s.safe(err.Error()))
			}
			return observer(ctx, q, m, err)
		}
	}
	s.budget.limit = int64(memoryLimitMiB) << 20
	answer, err := s.exchange(ctx, g, m, model, ch.Prompt, timeoutSeconds, maxOutputTokens)
	s.count()
	if err == nil {
		err = s.grade(answer, ch.Expected)
	}
	if err == nil {
		// These are exactly four number pairs. A matching number in a
		// reasoning summary must not erase a valid visible answer.
		answer = gateway.RedactSecret(answer, g.Key)
	} else {
		answer = s.safe(answer)
	}
	return answer, s.Evidence, s.diagnostic(ctx, err)
}

func (s *session) exchange(ctx context.Context, g gateway.Client, m *movie, model, prompt string, timeout, tokens int) (string, error) {
	s.input = []any{map[string]any{"role": "user", "content": []any{
		map[string]string{"type": "input_text", "text": prompt},
		map[string]string{"type": "input_video_reference", "execution": "client", "video_id": s.id},
	}}}
	body := map[string]any{
		"model": model, "stream": true, "store": false, "parallel_tool_calls": false, "max_output_tokens": tokens,
		"include": []string{"reasoning.encrypted_content"}, "tools": []any{map[string]string{"type": "video_read", "execution": "client"}},
	}
	if err := s.budget.reserve(len(prompt) + len(model) + 512); err != nil {
		return "", err
	}
	pending := 0
	for round := 1; ; round++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s.step = fmt.Sprintf("第 %d 轮视频请求", round)
		if s.budget.replay > s.budget.available()/3 {
			return "", errMemory
		}
		body["input"] = s.input
		next := len(s.Reads)
		output, calls, text, err := s.sendRound(gateway.WithLogicalRequest(ctx), g, body, timeout, tokens, round, pending)
		if err != nil {
			return "", err
		}
		for i := pending; i < next; i++ {
			s.Reads[i].State = "confirmed"
		}
		pending = next
		if len(calls) == 0 {
			return text, nil
		}
		s.step = fmt.Sprintf("准备第 %d 轮视频读取结果", round)
		if err := s.appendResults(ctx, m, output, calls, pending); err != nil {
			return "", err
		}
	}
}

// PostChatRaw handles transport failures. An invalid completed reply belongs
// to the same round, so retry only that input and keep its admission budget.
func (s *session) sendRound(ctx context.Context, g gateway.Client, body map[string]any, timeout, tokens, round, pending int) ([]json.RawMessage, []call, string, error) {
	v15 := gateway.UsesHubV15RetryPolicy(ctx)
	for {
		s.step = fmt.Sprintf("第 %d 轮视频请求", round)
		before := gateway.LogicalRequestAttempts(ctx)
		res, sendErr := g.PostChatRaw(ctx, "/responses", body, timeout)
		admitted := gateway.LogicalRequestAttempts(ctx) > before
		if res.Status != 0 || admitted {
			for i := pending; i < len(s.Reads); i++ {
				s.Reads[i].State = "sent"
			}
		}
		if sendErr != nil || res.Status != http.StatusOK || res.Err != "" {
			return nil, nil, "", s.requestError(res, sendErr, timeout)
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, "", err
		}
		s.step = fmt.Sprintf("核对第 %d 轮视频响应", round)
		output, err := s.completed(res, tokens)
		if err == nil {
			if !v15 {
				calls, text, err := s.parse(output, round)
				return output, calls, text, err
			}
			// A later invalid instruction must not reserve an earlier call ID
			// or imply that any of the requested media was actually read.
			trial := *s
			trial.seen, trial.Reads = maps.Clone(s.seen), slices.Clone(s.Reads)
			calls, text, parseErr := trial.parse(output, round)
			s.private = trial.private
			err = parseErr
			if err == nil && len(calls) == 0 && strings.TrimSpace(text) == "" {
				err = errors.New("上游没有返回视频读取指令或正文回答")
			}
			if err == nil {
				s.seen, s.Reads = trial.seen, trial.Reads
				return output, calls, text, nil
			}
		}
		if !v15 || !admitted {
			return nil, nil, "", err
		}
		reason := fmt.Sprintf("HTTP %d，%s", res.Status, s.safe(err.Error()))
		gateway.RecordLogicalFailure(ctx, reason)
		if !gateway.ShouldRetryLogicalRequest(ctx, res.Status, err) {
			return nil, nil, "", errors.New(gateway.LogicalFailureDetail(ctx, reason, ""))
		}
		if waitErr := gateway.WaitHubV15Retry(ctx, res.Status); waitErr != nil {
			stop := ""
			if ctx.Err() == nil {
				stop = waitErr.Error()
			}
			return nil, nil, "", errors.New(gateway.LogicalFailureDetail(ctx, reason, stop))
		}
	}
}
