package registry

import (
	"testing"

	"github.com/ai-process/ktms/internal/llm"
	"github.com/ai-process/ktms/internal/proxydb"
)

func TestSamplingSupport(t *testing.T) {
	claudeOld := llm.SamplingSupport{Temperature: true, TopP: true, Stop: true, MaxTemperature: 1, OneOfTemperatureTopP: true, NoBlankStop: true}
	claude3 := claudeOld
	claude3.OneOfTemperatureTopP = false
	claudeNew := llm.SamplingSupport{Stop: true, NoBlankStop: true}
	openAI := llm.AllSampling
	openAI.MaxStop = 4
	google := llm.AllSampling
	google.MaxStop = 5
	gemini3 := google
	gemini3.Reasoning = true
	cases := []struct {
		vendor, id string
		caps       []string
		want       llm.SamplingSupport
	}{
		{VendorOpenAI, "gpt-4.1-mini", nil, openAI},
		{VendorOpenAI, "gpt-5-mini", nil, llm.SamplingSupport{}},
		{VendorOpenAI, "o4-mini", nil, llm.SamplingSupport{}},
		{VendorOpenAI, "gpt-5-chat-latest", nil, openAI},
		{VendorOpenAI, "gpt-4.1-mini", []string{CapabilityNoSampling}, llm.SamplingSupport{}},
		{VendorOpenAI, "gpt-5.1", []string{CapabilitySampling}, openAI},
		{VendorOpenAI, "openai/gpt-5", nil, llm.SamplingSupport{}},
		{VendorOpenAI, "gpt-6-luna", nil, llm.SamplingSupport{}},
		{VendorOpenAI, "gpt-6.2-sol", nil, llm.SamplingSupport{}},
		{VendorAzure, "gpt-6.3-astra", nil, llm.SamplingSupport{}},
		{VendorOpenAI, "gpt-6-luna", []string{CapabilitySampling}, openAI},
		{VendorAzure, "gpt-62-sol", nil, llm.SamplingSupport{}},
		{VendorAzure, "gpt-5_prod", nil, llm.SamplingSupport{}},
		{VendorAzure, "gpt-35-turbo", nil, openAI},
		{VendorAzure, "gpt-41-mini", nil, openAI},
		{VendorAzure, "prod-o3", nil, llm.SamplingSupport{}},
		{VendorAzure, "chat-4o", nil, openAI},
		{VendorAnthropic, "claude-sonnet-4-6", nil, claudeOld},
		{VendorAnthropic, "claude-haiku-4-5-20251001", nil, claudeOld},
		{VendorAnthropic, "claude-sonnet-4-20250514", nil, claudeOld},
		{VendorAnthropic, "claude-3-5-haiku-latest", nil, claude3},
		{VendorAnthropic, "claude-3.5-sonnet", nil, claude3},
		{VendorAnthropic, "claude-sonnet-4-5-latest", nil, claudeOld},
		{VendorAnthropic, "claude-opus-4.7", nil, claudeNew},
		{VendorAnthropic, "claude-opus-4.1", nil, claudeOld},
		{VendorAnthropic, "my-claude-alias", []string{CapabilitySampling}, claudeOld},
		{VendorAnthropic, "claude-opus-4-7", nil, claudeNew},
		{VendorAnthropic, "claude-opus-5-5", nil, claudeNew},
		{VendorAnthropic, "claude-sonnet-4-60", nil, claudeNew},
		{VendorBedrock, "us.anthropic.claude-sonnet-4-5-20250929-v1:0", nil, claudeOld},
		{VendorBedrock, "anthropic.claude-opus-4-8", nil, claudeNew},
		{VendorOpenAI, "codex-mini-latest", nil, llm.SamplingSupport{}},
		{VendorBedrock, "arn:aws:bedrock:us-east-1:123:application-inference-profile/abc", nil, llm.SamplingSupport{Stop: true, NoBlankStop: true, MaxStop: 4}},
		{VendorBedrock, "arn:aws:bedrock:us-east-1:123:application-inference-profile/abc", []string{CapabilitySampling},
			llm.SamplingSupport{Temperature: true, TopP: true, Stop: true, MaxTemperature: 1, MaxStop: 4, OneOfTemperatureTopP: true, NoBlankStop: true}},
		{VendorBedrock, "amazon.nova-pro-v1:0", nil, llm.SamplingSupport{Temperature: true, TopP: true, Stop: true, MaxTemperature: 1, MaxStop: 4}},
		{VendorMistral, "mistral-small-latest", nil, llm.SamplingSupport{Temperature: true, TopP: true, Stop: true, MaxTemperature: 1.5}},
		{VendorDeepSeek, "deepseek-chat", nil, llm.SamplingSupport{Temperature: true, TopP: true, Stop: true, MaxStop: 16}},
		{VendorLocal, "qwen3:8b", nil, llm.AllSampling},
		{VendorTypeSafe, "typesafe", nil, llm.SamplingSupport{}},
		{VendorGoogle, "gemini-2.5-flash", nil, google},
		{VendorGoogle, "gemini-3.1-pro-preview", nil, gemini3},
		{VendorGoogle, "gemini-3.6-flash", nil, gemini3},
		{VendorGoogle, "gemini-3.8-flash-tts", nil, google},
		{VendorGoogle, "models/gemini-3-flash-image", nil, google},
	}
	for _, c := range cases {
		m := &proxydb.Model{ID: c.id, Vendor: c.vendor, Capabilities: c.caps}
		if got := SamplingSupport(m); got != c.want {
			t.Errorf("%s %s: got %+v, want %+v", c.vendor, c.id, got, c.want)
		}
	}
}
