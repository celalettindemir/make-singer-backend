package client

import "context"

// ChatClient is one AI provider that turns a system and a user prompt into
// the model's text answer. The lyrics service asks for JSON in the prompt;
// each client uses its provider's JSON mode where it has one.
type ChatClient interface {
	ChatCompletion(ctx context.Context, system, user string, temperature float64) (string, error)
	// ChatStream asks for plain text and calls onText with each text delta in
	// order. It returns onText's error unchanged and stops the provider call.
	ChatStream(ctx context.Context, system, user string, temperature float64, onText func(text string) error) error
	// Temperatures returns the configured temperatures for generation and rewriting.
	Temperatures() (generate, rewrite float64)
	IsConfigured() bool
}

var _ ChatClient = (*GroqClient)(nil)

// ChatOptions overrides the client's settings for one call. Zero values keep
// the client's own.
type ChatOptions struct {
	// ReasoningEffort is the provider's effort level (OpenAI reasoning_effort,
	// Anthropic output_config.effort). A level the provider does not know is
	// mapped to its lowest one; Groq ignores it.
	ReasoningEffort string
	// MaxTokens caps the answer (reasoning included).
	MaxTokens int
}

// OptionChatClient is a ChatClient that can take per-call options. The draft
// call uses it to ask for a fast, short answer without touching the lyrics
// settings.
type OptionChatClient interface {
	ChatClient
	ChatCompletionWith(ctx context.Context, system, user string, temperature float64, opts ChatOptions) (string, error)
}

var (
	_ OptionChatClient = (*OpenAIClient)(nil)
	_ OptionChatClient = (*AnthropicClient)(nil)
	_ OptionChatClient = (*GroqClient)(nil)
)
