package llm

import (
	"bufio"
	"bytes"
	"encoding/json"

	kapv1alpha1 "github.com/MinhQuang02/kube-agent-platform/api/v1alpha1"
	"github.com/MinhQuang02/kube-agent-platform/internal/money"
)

// Usage is the token usage of a model call.
type Usage struct {
	// InputTokens are input tokens billed at the regular input price. Cached
	// input tokens are not included.
	InputTokens int64
	// CachedInputTokens are input tokens read from the provider's prompt cache.
	CachedInputTokens int64
	// CacheWriteTokens are input tokens written to the provider's prompt cache.
	CacheWriteTokens int64
	// OutputTokens are generated tokens, including reasoning tokens.
	OutputTokens int64
}

// Total returns the total number of tokens.
func (u Usage) Total() int64 {
	return u.InputTokens + u.CachedInputTokens + u.CacheWriteTokens + u.OutputTokens
}

// IsZero reports whether no usage was recorded.
func (u Usage) IsZero() bool { return u == Usage{} }

// merge keeps the larger value of every field. Streams may report usage
// several times, cumulatively, and some providers report input tokens only in
// a later event.
func (u *Usage) merge(o Usage) {
	u.InputTokens = max(u.InputTokens, o.InputTokens)
	u.CachedInputTokens = max(u.CachedInputTokens, o.CachedInputTokens)
	u.CacheWriteTokens = max(u.CacheWriteTokens, o.CacheWriteTokens)
	u.OutputTokens = max(u.OutputTokens, o.OutputTokens)
}

// Pricing is the price of a model in micro-dollars per one million tokens.
type Pricing struct {
	Input       money.Micros
	CachedInput money.Micros
	Output      money.Micros
}

// PricingFrom converts API pricing. Cached input defaults to the input price.
func PricingFrom(p *kapv1alpha1.ModelPricing) (Pricing, error) {
	if p == nil {
		return Pricing{}, nil
	}
	in, err := money.Parse(string(p.InputPerMillionTokens))
	if err != nil {
		return Pricing{}, err
	}
	out, err := money.Parse(string(p.OutputPerMillionTokens))
	if err != nil {
		return Pricing{}, err
	}
	cached := in
	if p.CachedInputPerMillionTokens != nil {
		if cached, err = money.Parse(string(*p.CachedInputPerMillionTokens)); err != nil {
			return Pricing{}, err
		}
	}
	return Pricing{Input: in, CachedInput: cached, Output: out}, nil
}

// Cost returns the cost of the usage. Cache writes are charged at the input price.
func (p Pricing) Cost(u Usage) money.Micros {
	return money.TokenCost(u.InputTokens+u.CacheWriteTokens, p.Input) +
		money.TokenCost(u.CachedInputTokens, p.CachedInput) +
		money.TokenCost(u.OutputTokens, p.Output)
}

// maxBufferedResponse bounds the memory used to parse non-streamed responses.
// Usage of larger responses is not extracted.
const maxBufferedResponse = 16 << 20

// UsageRecorder observes a response body as it is relayed to the agent and
// extracts the token usage. Write never fails, so it can be used with
// io.TeeReader or io.MultiWriter without affecting the relayed response.
type UsageRecorder struct {
	provider kapv1alpha1.ProviderType
	stream   bool
	usage    Usage
	found    bool

	buf      bytes.Buffer // non-streamed body, or the incomplete last line of a stream
	overflow bool
}

// NewUsageRecorder returns a recorder for a response of the given provider.
func NewUsageRecorder(provider kapv1alpha1.ProviderType, stream bool) *UsageRecorder {
	return &UsageRecorder{provider: provider, stream: stream}
}

// Write consumes response bytes.
func (r *UsageRecorder) Write(p []byte) (int, error) {
	if r.overflow {
		return len(p), nil
	}
	r.buf.Write(p)
	if r.stream {
		r.consumeLines()
	}
	if r.buf.Len() > maxBufferedResponse {
		r.overflow = true
		r.buf.Reset()
	}
	return len(p), nil
}

// Finish processes any remaining buffered data and returns the usage and
// whether usage was found in the response.
func (r *UsageRecorder) Finish() (Usage, bool) {
	if !r.overflow {
		if r.stream {
			r.processLine(bytes.TrimRight(r.buf.Bytes(), "\r"))
		} else {
			r.processJSON(r.buf.Bytes())
		}
		r.buf.Reset()
	}
	return r.usage, r.found
}

// consumeLines processes complete lines of a server-sent event stream and keeps
// a trailing partial line buffered.
func (r *UsageRecorder) consumeLines() {
	data := r.buf.Bytes()
	last := bytes.LastIndexByte(data, '\n')
	if last < 0 {
		return
	}
	sc := bufio.NewScanner(bytes.NewReader(data[:last+1]))
	sc.Buffer(make([]byte, 0, 64<<10), maxBufferedResponse)
	for sc.Scan() {
		r.processLine(bytes.TrimRight(sc.Bytes(), "\r"))
	}
	rest := append([]byte(nil), data[last+1:]...)
	r.buf.Reset()
	r.buf.Write(rest)
}

func (r *UsageRecorder) processLine(line []byte) {
	payload, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	r.processJSON(payload)
}

// usageFields covers the usage objects of both APIs.
type usageFields struct {
	// OpenAI chat completions and embeddings.
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	// OpenAI responses and Anthropic messages.
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	// Anthropic prompt caching.
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

// envelope locates usage objects in response bodies and stream events:
//   - top level "usage": OpenAI chat completions, embeddings and Anthropic
//     messages, and the Anthropic message_delta event;
//   - "message.usage": the Anthropic message_start event;
//   - "response.usage": the OpenAI responses API completion events.
type envelope struct {
	Usage   *usageFields `json:"usage"`
	Message *struct {
		Usage *usageFields `json:"usage"`
	} `json:"message"`
	Response *struct {
		Usage *usageFields `json:"usage"`
	} `json:"response"`
}

func (r *UsageRecorder) processJSON(data []byte) {
	if len(bytes.TrimSpace(data)) == 0 {
		return
	}
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return
	}
	for _, u := range []*usageFields{env.Usage, messageUsage(&env), responseUsage(&env)} {
		if u != nil {
			r.usage.merge(r.normalize(u))
			r.found = true
		}
	}
}

func messageUsage(e *envelope) *usageFields {
	if e.Message == nil {
		return nil
	}
	return e.Message.Usage
}

func responseUsage(e *envelope) *usageFields {
	if e.Response == nil {
		return nil
	}
	return e.Response.Usage
}

func (r *UsageRecorder) normalize(u *usageFields) Usage {
	if r.provider == kapv1alpha1.ProviderTypeAnthropic {
		// Anthropic input_tokens exclude cache reads and writes.
		return Usage{
			InputTokens:       u.InputTokens,
			CachedInputTokens: u.CacheReadInputTokens,
			CacheWriteTokens:  u.CacheCreationInputTokens,
			OutputTokens:      u.OutputTokens,
		}
	}
	// OpenAI input counts include cached tokens.
	input, cached, output := u.PromptTokens, u.PromptTokensDetails.CachedTokens, u.CompletionTokens
	if u.InputTokens > 0 || u.OutputTokens > 0 {
		input, cached, output = u.InputTokens, u.InputTokensDetails.CachedTokens, u.OutputTokens
	}
	cached = min(cached, input)
	return Usage{InputTokens: input - cached, CachedInputTokens: cached, OutputTokens: output}
}
