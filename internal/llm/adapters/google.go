package adapters

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
	"google.golang.org/genai"
	"google.golang.org/grpc/codes"

	"github.com/ai-process/ktms/internal/audio"
	"github.com/ai-process/ktms/internal/llm"
)

// ttsOutputSampleRate is what Gemini TTS produces (16-bit LE mono PCM) when the
// response MIME type omits an explicit rate.
const ttsOutputSampleRate = 24000

var inlineBatchSizeThreshold = 15 * 1024 * 1024 // 15 MB

type GoogleAdapter struct {
	geminiClient *genai.Client
	throttle     *llm.ThrottleControl
	model        string
	ttsModel     string
	ttsVoice     string
	imageModel   string
	softSchema   bool
	sampling     llm.SamplingSupport
}

func NewGoogleAdapter(geminiClient *genai.Client, model string, throttle *llm.ThrottleControl) *GoogleAdapter {
	return &GoogleAdapter{
		geminiClient: geminiClient,
		model:        model,
		throttle:     throttle,
		// Nano Banana 2 Lite: newest and cheapest of the flash image line.
	}
}

func (a *GoogleAdapter) SetSoftSchema(s bool) {
	a.softSchema = s
}

// SetSampling sets the sampling fields the model takes.
func (a *GoogleAdapter) SetSampling(s llm.SamplingSupport) { a.sampling = s }

func (a *GoogleAdapter) GenerateText(ctx context.Context, chat *llm.ChatContext) (*llm.Response, error) {
	// Built once, not per attempt: buildSystemInstruction consumes the chat's
	// per-request instruction, so rebuilding would silently drop it on the retry.
	config := a.buildGenerateConfig(chat)

	contents := a.contextToContents(chat.GetMessages())
	if len(contents) == 0 {
		return nil, fmt.Errorf("GoogleAdapter: no non-empty messages, cannot generate text")
	}

	result, finishReason, err := a.generateOnce(ctx, contents, config)
	if err != nil {
		return nil, err
	}

	// Thinking tokens are charged against MaxOutputTokens, and thinking is on by
	// default for every model here, so a ceiling can be spent entirely on thinking
	// and come back with nothing. Lift it and retry rather than fail a job that
	// would have succeeded uncapped — this log line is the signal to raise the tier.
	if finishReason == genai.FinishReasonMaxTokens && config.MaxOutputTokens > 0 {
		log.Warn().Str("model", a.model).Int32("ceiling", config.MaxOutputTokens).
			Msg("GoogleAdapter: output ceiling exhausted, retrying uncapped")
		config.MaxOutputTokens = 0
		result, finishReason, err = a.generateOnce(ctx, contents, config)
		if err != nil {
			return nil, err
		}
	}

	return a.parseGenerateContentResponse(result, finishReason, chat.GetResponseSchema())
}

func (a *GoogleAdapter) parseGenerateContentResponse(result *genai.GenerateContentResponse, finishReason genai.FinishReason, schema *llm.ResponseSchema) (*llm.Response, error) {
	text := result.Text()

	// Truncated even without a ceiling: the model's own limit was reached, so the
	// payload is half-written and every structured caller here unmarshals JSON.
	if finishReason == genai.FinishReasonMaxTokens {
		return nil, llm.TruncatedError("GoogleAdapter", a.model, len(text))
	}

	var toolCalls []*llm.ToolCall
	if len(result.Candidates) > 0 && result.Candidates[0].Content != nil {
		for _, part := range result.Candidates[0].Content.Parts {
			if part.FunctionCall != nil {
				argsJSON, _ := json.Marshal(part.FunctionCall.Args)
				id := part.FunctionCall.ID
				if id == "" {
					id = fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, len(toolCalls))
				}
				toolCalls = append(toolCalls, &llm.ToolCall{
					ID:   id,
					Type: "function",
					Function: llm.FunctionCall{
						Name:      part.FunctionCall.Name,
						Arguments: string(argsJSON),
					},
				})
			}
		}
	}

	if text == "" && len(toolCalls) == 0 {
		return nil, fmt.Errorf("GoogleAdapter: empty response (finish reason: %s)", finishReason)
	}

	//trim "```json" at the beginning and "```" at the end
	if len(text) >= 10 && text[:7] == "```json" {
		text = text[7:]
		if text[len(text)-3:] == "```" {
			text = text[:len(text)-3]
		}
	}

	// A tool-call reply has no text to check; its arguments are checked upstream.
	if schema != nil && a.softSchema && len(toolCalls) == 0 {
		if err := llm.CheckResponseSchema(text, schema); err != nil {
			return nil, err
		}
	}

	calculatedFinishReason := mapGeminiFinishReason(finishReason, len(toolCalls) > 0)

	response := &llm.Response{}
	response.AddMessage(&llm.Message{
		Type:         llm.MessageTypeBot,
		Text:         text,
		ToolCalls:    toolCalls,
		FinishReason: calculatedFinishReason,
	})
	if result.UsageMetadata != nil {
		response.Usage.Input = int(result.UsageMetadata.PromptTokenCount)
		response.Usage.CacheRead = geminiCacheRead(result.UsageMetadata.CachedContentTokenCount, result.UsageMetadata.PromptTokenCount)
		if result.UsageMetadata.CandidatesTokenCount > 0 {
			response.Usage.Output = int(result.UsageMetadata.CandidatesTokenCount)
		} else if result.UsageMetadata.TotalTokenCount >= result.UsageMetadata.PromptTokenCount {
			response.Usage.Output = int(result.UsageMetadata.TotalTokenCount - result.UsageMetadata.PromptTokenCount)
		}
	}
	return response, nil
}

// contextToContents maps the whole conversation to genai contents, keeping roles:
// user messages stay user turns, assistant messages stay model turns. A trailing
// model turn is valid for Gemini — generation continues from it, so flows that
// end the context with an assistant message (e.g. answer generation, where the
// exercise question is a bot turn) keep their intended semantics.
// System messages are excluded: they go through buildSystemInstruction.
func (a *GoogleAdapter) contextToContents(messages []*llm.Message) []*genai.Content {
	functionNameByID := make(map[string]string)
	for _, message := range messages {
		for _, tc := range message.ToolCalls {
			if tc.ID != "" && tc.Function.Name != "" {
				functionNameByID[tc.ID] = tc.Function.Name
			}
		}
	}

	var contents []*genai.Content
	for i := 0; i < len(messages); {
		message := messages[i]
		switch message.Type {
		case llm.MessageTypeUser:
			if len(message.Parts) > 0 {
				var parts []*genai.Part
				hasTextPart := false
				for _, p := range message.Parts {
					switch p.Type {
					case llm.ContentPartTypeText:
						if p.Text != "" {
							hasTextPart = true
							parts = append(parts, genai.NewPartFromText(p.Text))
						}
					case llm.ContentPartTypeImage, llm.ContentPartTypeAudio, llm.ContentPartTypeDocument:
						if len(p.Data) > 0 {
							mime := p.MimeType
							if mime == "" {
								if p.Type == llm.ContentPartTypeImage {
									mime = "image/jpeg"
								} else if p.Type == llm.ContentPartTypeAudio {
									mime = "audio/wav"
								} else if p.Type == llm.ContentPartTypeDocument {
									mime = "application/pdf"
								}
							}
							parts = append(parts, genai.NewPartFromBytes(p.Data, mime))
						} else if p.URL != "" {
							parts = append(parts, genai.NewPartFromURI(p.URL, p.MimeType))
						}
					}
				}
				if !hasTextPart && strings.TrimSpace(message.Text) != "" {
					parts = append([]*genai.Part{genai.NewPartFromText(message.Text)}, parts...)
				}
				if len(parts) > 0 {
					contents = append(contents, genai.NewContentFromParts(parts, genai.RoleUser))
				}
			} else if message.Text != "" {
				contents = append(contents, genai.NewContentFromText(message.Text, genai.RoleUser))
			}
			i++
		case llm.MessageTypeBot:
			var parts []*genai.Part
			if message.Text != "" {
				parts = append(parts, genai.NewPartFromText(message.Text))
			}
			for _, tc := range message.ToolCalls {
				var args map[string]any
				if tc.Function.Arguments != "" {
					_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
				}
				fcPart := genai.NewPartFromFunctionCall(tc.Function.Name, args)
				if fcPart.FunctionCall != nil {
					fcPart.FunctionCall.ID = tc.ID
				}
				parts = append(parts, fcPart)
			}
			if len(parts) > 0 {
				contents = append(contents, genai.NewContentFromParts(parts, genai.RoleModel))
			}
			i++
		case llm.MessageTypeTool:
			var parts []*genai.Part
			for i < len(messages) && messages[i].Type == llm.MessageTypeTool {
				toolMsg := messages[i]
				fnName := functionNameByID[toolMsg.ToolCallID]
				if fnName == "" {
					fnName = toolMsg.ToolCallID
				}
				var respMap map[string]any
				if err := json.Unmarshal([]byte(toolMsg.Text), &respMap); err != nil {
					respMap = map[string]any{"output": toolMsg.Text}
				}
				respPart := genai.NewPartFromFunctionResponse(fnName, respMap)
				if respPart.FunctionResponse != nil {
					respPart.FunctionResponse.ID = toolMsg.ToolCallID
				}
				parts = append(parts, respPart)
				i++
			}
			if len(parts) > 0 {
				contents = append(contents, genai.NewContentFromParts(parts, genai.RoleUser))
			}
		default:
			i++
		}
	}
	return contents
}

// generateOnce performs a single GenerateContent call, reporting the candidate's
// finish reason alongside the result so callers can react to a truncated response.
func (a *GoogleAdapter) generateOnce(ctx context.Context, contents []*genai.Content, config *genai.GenerateContentConfig) (*genai.GenerateContentResponse, genai.FinishReason, error) {
	a.throttle.WaitForSlot()
	result, err := a.geminiClient.Models.GenerateContent(ctx, a.model, contents, config)
	if err != nil {
		return nil, genai.FinishReasonUnspecified, err
	}
	finishReason := genai.FinishReasonUnspecified
	if len(result.Candidates) > 0 {
		finishReason = result.Candidates[0].FinishReason
	}
	return result, finishReason, nil
}

// GenerateTextStream implements llm.StreamAdapter for Google Gemini.
func (a *GoogleAdapter) GenerateTextStream(ctx context.Context, chat *llm.ChatContext, onChunk func(llm.StreamChunk) error) error {
	config := a.buildGenerateConfig(chat)
	contents := a.contextToContents(chat.GetMessages())
	if len(contents) == 0 {
		return fmt.Errorf("GoogleAdapter: no non-empty messages, cannot generate text")
	}

	a.throttle.WaitForSlot()
	var (
		callIndex   int
		hasToolCall bool
	)
	for resp, err := range a.geminiClient.Models.GenerateContentStream(ctx, a.model, contents, config) {
		if err != nil {
			return err
		}

		var streamChunk llm.StreamChunk
		if resp.UsageMetadata != nil {
			streamChunk.Usage = &llm.TokensUsage{
				Input:     int(resp.UsageMetadata.PromptTokenCount),
				CacheRead: geminiCacheRead(resp.UsageMetadata.CachedContentTokenCount, resp.UsageMetadata.PromptTokenCount),
			}
			if resp.UsageMetadata.CandidatesTokenCount > 0 {
				streamChunk.Usage.Output = int(resp.UsageMetadata.CandidatesTokenCount)
			}
		}

		if len(resp.Candidates) > 0 {
			cand := resp.Candidates[0]
			if cand.Content != nil {
				for _, part := range cand.Content.Parts {
					if part.Text != "" {
						streamChunk.Delta += part.Text
					}
					if part.FunctionCall != nil {
						hasToolCall = true
						argsJSON, _ := json.Marshal(part.FunctionCall.Args)
						id := part.FunctionCall.ID
						if id == "" {
							id = fmt.Sprintf("call_%s_%d", part.FunctionCall.Name, callIndex)
						}
						streamChunk.ToolCallChunks = append(streamChunk.ToolCallChunks, &llm.ToolCallChunk{
							Index:          int32(callIndex),
							ID:             id,
							Type:           "function",
							Name:           part.FunctionCall.Name,
							ArgumentsDelta: string(argsJSON),
						})
						callIndex++
					}
				}
			}

			if cand.FinishReason != "" && cand.FinishReason != genai.FinishReasonUnspecified {
				streamChunk.FinishReason = mapGeminiFinishReason(cand.FinishReason, hasToolCall)
			}
		}

		if len(streamChunk.ToolCallChunks) > 0 && streamChunk.FinishReason == "" {
			streamChunk.FinishReason = "tool_calls"
		}

		if streamChunk.Delta != "" || streamChunk.FinishReason != "" || streamChunk.Usage != nil || len(streamChunk.ToolCallChunks) > 0 {
			if err := onChunk(streamChunk); err != nil {
				return err
			}
		}
	}

	return nil
}

// mapGeminiFinishReason maps vendor stop conditions to OpenAI standards
// so clients receive content_filter or tool_calls rather than vendor enums.
func mapGeminiFinishReason(fr genai.FinishReason, hasToolCall bool) string {
	if hasToolCall {
		return "tool_calls"
	}
	switch fr {
	case genai.FinishReasonStop:
		return "stop"
	case genai.FinishReasonMaxTokens:
		return "length"
	case genai.FinishReasonSafety,
		genai.FinishReasonImageSafety,
		genai.FinishReasonBlocklist,
		genai.FinishReasonProhibitedContent,
		genai.FinishReasonSPII,
		genai.FinishReasonRecitation:
		return "content_filter"
	default:
		if fr == "" || fr == genai.FinishReasonUnspecified {
			return "stop"
		}
		return strings.ToLower(string(fr))
	}
}

// buildGenerateConfig assembles the per-request vendor config: system instruction,
// output ceiling, and JSON response schema. Split out from GenerateText so the
// wiring is testable without a live client.
func (a *GoogleAdapter) buildGenerateConfig(chat *llm.ChatContext) *genai.GenerateContentConfig {
	config := &genai.GenerateContentConfig{
		SystemInstruction: a.buildSystemInstruction(chat),
	}

	// Clamped: the field is int32 and a caller-supplied value beyond that would
	// wrap negative, which the vendor reads as a nonsense ceiling.
	if max := chat.GetMaxOutputTokens(); max > 0 {
		if max > math.MaxInt32 {
			max = math.MaxInt32
		}
		config.MaxOutputTokens = int32(max)
	}
	s, _ := a.sampling.Apply(chat.GetSampling())
	if s.Temperature != nil {
		config.Temperature = genai.Ptr(float32(*s.Temperature))
	}
	if s.TopP != nil {
		config.TopP = genai.Ptr(float32(*s.TopP))
	}
	config.StopSequences = s.Stop
	if s.Seed != nil {
		// Gemini's seed is 32-bit; a wider one wraps, still the same per value.
		config.Seed = genai.Ptr(int32(*s.Seed))
	}
	if s.Reasoning != "" {
		config.ThinkingConfig = &genai.ThinkingConfig{ThinkingLevel: genai.ThinkingLevel(strings.ToUpper(s.Reasoning))}
	}

	if chat.GetResponseSchema() != nil {
		if genaiSchema := convertSchemaToGenai(llm.EnforceAllRequired(chat.GetResponseSchema())); genaiSchema != nil {
			config.ResponseSchema = genaiSchema
			// Response schema requires application/json MIME type
			config.ResponseMIMEType = "application/json"
		}
	}

	if len(chat.GetTools()) > 0 {
		var fds []*genai.FunctionDeclaration
		for _, t := range chat.GetTools() {
			fd := &genai.FunctionDeclaration{
				Name:        t.Function.Name,
				Description: t.Function.Description,
			}
			if t.Function.Parameters != nil {
				fd.Parameters = convertSchemaToGenai(t.Function.Parameters)
			}
			fds = append(fds, fd)
		}
		tool := &genai.Tool{FunctionDeclarations: fds}
		if chat.GoogleSearchEnabled() && config.ResponseSchema == nil {
			tool.GoogleSearch = &genai.GoogleSearch{}
		}
		config.Tools = append(config.Tools, tool)

		if tc := chat.GetToolChoice(); tc != nil {
			switch tc.Mode {
			case "auto":
				config.ToolConfig = &genai.ToolConfig{
					FunctionCallingConfig: &genai.FunctionCallingConfig{
						Mode: genai.FunctionCallingConfigModeAuto,
					},
				}
			case "none":
				config.ToolConfig = &genai.ToolConfig{
					FunctionCallingConfig: &genai.FunctionCallingConfig{
						Mode: genai.FunctionCallingConfigModeNone,
					},
				}
			case "required":
				config.ToolConfig = &genai.ToolConfig{
					FunctionCallingConfig: &genai.FunctionCallingConfig{
						Mode: genai.FunctionCallingConfigModeAny,
					},
				}
			case "specific":
				config.ToolConfig = &genai.ToolConfig{
					FunctionCallingConfig: &genai.FunctionCallingConfig{
						Mode:                 genai.FunctionCallingConfigModeAny,
						AllowedFunctionNames: []string{tc.SpecificFunctionName},
					},
				}
			}
		}
	} else if chat.GoogleSearchEnabled() {
		if config.ResponseSchema != nil {
			// Gemini rejects search grounding combined with a JSON response schema;
			// the schema is the caller's contract, so the tool is what gets dropped.
			log.Warn().Msg("google search grounding dropped: incompatible with a response schema")
		} else {
			config.Tools = []*genai.Tool{{GoogleSearch: &genai.GoogleSearch{}}}
		}
	}
	return config
}

// buildSystemInstruction combines base system instruction and per-request instruction
func (a *GoogleAdapter) buildSystemInstruction(chat *llm.ChatContext) *genai.Content {
	text := buildSystemInstructionText(chat)
	if text == "" {
		return genai.NewContentFromText(defaultSystemInstruction, genai.RoleUser)
	}
	return genai.NewContentFromText(text, "")
}

func convertLLMSchemaPropertyTypeToGenaiType(llmType llm.SchemaPropertyType) genai.Type {
	switch llmType {
	case llm.SchemaPropertyTypeString:
		return genai.TypeString
	case llm.SchemaPropertyTypeInteger:
		return genai.TypeInteger
	case llm.SchemaPropertyTypeNumber:
		return genai.TypeNumber
	case llm.SchemaPropertyTypeBoolean:
		return genai.TypeBoolean
	case llm.SchemaPropertyTypeObject:
		return genai.TypeObject
	case llm.SchemaPropertyTypeArray:
		return genai.TypeArray
	default:
		return genai.TypeUnspecified
	}
}

func convertPropertySchemaToGenai(llmProperty *llm.SchemaProperty) *genai.Schema {
	if llmProperty == nil {
		return nil
	}

	description, format, enum := schemaHints(llmProperty, genaiFormatOK)
	genaiSchema := &genai.Schema{
		Type:        convertLLMSchemaPropertyTypeToGenaiType(llmProperty.Type),
		Description: description,
		Format:      format,
		Enum:        enum,
	}

	// Handle nullable types: JSON Schema uses ["type", "null"] for nullable fields
	// Since genai.Schema might not support this directly, we note it in the description
	// The field being optional (not in Required) should allow null values
	if llmProperty.Nullable && genaiSchema.Description != "" {
		genaiSchema.Description += " (nullable: can be null)"
	} else if llmProperty.Nullable {
		genaiSchema.Description = "nullable: can be null"
	}

	if len(llmProperty.Properties) > 0 {
		genaiSchema.Properties = make(map[string]*genai.Schema)
		for name, prop := range llmProperty.Properties {
			genaiSchema.Properties[name] = convertPropertySchemaToGenai(prop)
		}
	}

	if llmProperty.Items != nil {
		genaiSchema.Items = convertPropertySchemaToGenai(llmProperty.Items)
	}

	// Add required fields if this is an object type with required fields
	if len(llmProperty.Required) > 0 {
		genaiSchema.Required = llmProperty.Required
	}

	return genaiSchema
}

// genaiFormats are the formats Gemini accepts per type; others would fail the
// request, so they move into the description instead.
var genaiFormats = map[llm.SchemaPropertyType]map[string]bool{
	llm.SchemaPropertyTypeString:  {"date-time": true},
	llm.SchemaPropertyTypeInteger: {"int32": true, "int64": true},
	llm.SchemaPropertyTypeNumber:  {"float": true, "double": true},
}

func genaiFormatOK(typ llm.SchemaPropertyType, format string) bool {
	return genaiFormats[typ][format]
}

func convertSchemaToGenai(llmResponseSchema *llm.ResponseSchema) *genai.Schema {
	if llmResponseSchema == nil {
		return nil
	}

	genaiSchema := &genai.Schema{
		Type:     convertLLMSchemaPropertyTypeToGenaiType(llmResponseSchema.Type),
		Required: llmResponseSchema.Required,
	}

	if len(llmResponseSchema.Properties) > 0 {
		genaiSchema.Properties = make(map[string]*genai.Schema)
		for name, prop := range llmResponseSchema.Properties {
			genaiSchema.Properties[name] = convertPropertySchemaToGenai(prop)
		}
	}

	if llmResponseSchema.Items != nil {
		genaiSchema.Items = convertPropertySchemaToGenai(llmResponseSchema.Items)
	}

	return genaiSchema
}

// speakInstruction steers the TTS model to read the phrase verbatim; without it
// it occasionally treats the text as a task and answers it ("tried to generate
// text" 400s). Naming the language is load-bearing: Cyrillic scripts (Serbian,
// Russian, Bulgarian, …) share most letters, so without an explicit language
// Gemini defaults to the dominant one (Russian) and mispronounces the rest.
func speakInstruction(language string) string {
	if l := strings.TrimSpace(language); l != "" {
		return "Read the following aloud in " + l + ", exactly as written, with native " + l + " pronunciation. Do not translate it:\n\n"
	}
	return "Read the following aloud exactly as written, in its native pronunciation:\n\n"
}

// ttsTranscriptOnly reports whether a Gemini TTS model reads its input strictly as
// a transcript (3.8 and later): speakInstruction would be spoken aloud there, and
// the language is detected from the text.
func ttsTranscriptOnly(model string) bool {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(model, "models/"), "gemini-")
	if !ok {
		return false
	}
	version, _, _ := strings.Cut(rest, "-")
	majorStr, minorStr, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorStr)
	if err != nil {
		return false
	}
	minor := 0
	if minorStr != "" {
		if minor, err = strconv.Atoi(minorStr); err != nil {
			return false
		}
	}
	return major > 3 || major == 3 && minor >= 8
}

// ttsInput is the text a TTS model is given for a phrase.
func ttsInput(model, language, text string) string {
	if ttsTranscriptOnly(model) {
		return text
	}
	return speakInstruction(language) + text
}

// speechPCM collects the 16-bit mono PCM of a TTS reply and its rate. Older models
// send raw PCM ("audio/L16;rate=24000"); 3.8 sends a WAV file per part.
func speechPCM(parts []*genai.Part) (pcm []byte, rate int, err error) {
	rate = ttsOutputSampleRate
	for _, part := range parts {
		if part == nil || part.InlineData == nil || len(part.InlineData.Data) == 0 {
			continue
		}
		data := part.InlineData.Data
		if audio.IsWAV(data) {
			samples, r, err := audio.DecodeWAV(data)
			if err != nil {
				return nil, 0, err
			}
			pcm, rate = append(pcm, samples...), r
			continue
		}
		pcm = append(pcm, data...)
		if r := mimeSampleRate(part.InlineData.MIMEType); r > 0 {
			rate = r
		}
	}
	return pcm, rate, nil
}

// mimeSampleRate parses the rate from a PCM MIME type like
// "audio/L16;codec=pcm;rate=24000"; 0 when absent.
func mimeSampleRate(mime string) int {
	for _, param := range strings.Split(mime, ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(param), "rate="); ok {
			if rate, err := strconv.Atoi(v); err == nil && rate > 0 {
				return rate
			}
		}
	}
	return 0
}

// SetImageModel overrides the native image model used by GenerateImage.
// Empty keeps the default.
func (a *GoogleAdapter) SetImageModel(model string) {
	if model != "" {
		a.imageModel = model
	}
}

// GenerateImage renders one image from a text prompt via Gemini's native image
// modality. Like TTS, the image model is its own setting, not a chat tier.
func (a *GoogleAdapter) GenerateImage(ctx context.Context, prompt, userID string, meta map[string]string) (*llm.ImageResult, error) {
	failed := func(err error) (*llm.ImageResult, error) {
		return &llm.ImageResult{Model: a.imageModel}, err
	}

	cfg := &genai.GenerateContentConfig{
		ResponseModalities: []string{string(genai.ModalityImage)},
		// Landscape: these images are chat photo captions, never posters.
		ImageConfig: &genai.ImageConfig{AspectRatio: "16:9"},
	}
	contents := []*genai.Content{genai.NewContentFromText(prompt, genai.RoleUser)}

	a.throttle.WaitForSlot()
	resp, err := a.geminiClient.Models.GenerateContent(ctx, a.imageModel, contents, cfg)
	if err != nil {
		return failed(fmt.Errorf("gemini image: %w", err))
	}

	result := &llm.ImageResult{Model: a.imageModel}
	for _, cand := range resp.Candidates {
		if cand.Content == nil {
			continue
		}
		for _, part := range cand.Content.Parts {
			if part.InlineData == nil || len(part.InlineData.Data) == 0 {
				continue
			}
			result.Data = part.InlineData.Data
			result.MimeType = part.InlineData.MIMEType
			break
		}
		if len(result.Data) > 0 {
			break
		}
	}
	if len(result.Data) == 0 {
		return failed(fmt.Errorf("no image in Gemini response"))
	}
	if resp.UsageMetadata != nil {
		result.Usage.Input = int(resp.UsageMetadata.PromptTokenCount)
		result.Usage.Output = int(resp.UsageMetadata.CandidatesTokenCount)
	}
	return result, nil
}

// SetTTS overrides the text-to-speech model and voice used by SynthesizeSpeech.
// Empty values keep the defaults.
func (a *GoogleAdapter) SetTTS(model, voice string) {
	if model != "" {
		a.ttsModel = model
	}
	if voice != "" {
		a.ttsVoice = voice
	}
}

// SynthesizeSpeech generates OGG/Opus audio for a short phrase. Gemini returns
// PCM (raw or in WAV), which is transcoded to OGG/Opus via ffmpeg (must be on PATH).
func (a *GoogleAdapter) SynthesizeSpeech(ctx context.Context, text, language, userID string, meta map[string]string) (*llm.SpeechResult, error) {
	// failed carries the actual TTS model alongside an error so usage tracking
	// records the real model (not the wrapping candidate's chat-model label).
	failed := func(err error) (*llm.SpeechResult, error) {
		return &llm.SpeechResult{Model: a.ttsModel}, err
	}
	if !audio.Available() {
		return failed(audio.ErrFFmpegMissing)
	}

	cfg := &genai.GenerateContentConfig{
		ResponseModalities: []string{string(genai.ModalityAudio)},
		SpeechConfig:       &genai.SpeechConfig{},
	}
	if a.ttsVoice != "" {
		cfg.SpeechConfig.VoiceConfig = &genai.VoiceConfig{
			PrebuiltVoiceConfig: &genai.PrebuiltVoiceConfig{VoiceName: a.ttsVoice},
		}
	}
	contents := []*genai.Content{genai.NewContentFromText(ttsInput(a.ttsModel, language, text), genai.RoleUser)}

	var lastErr error
	// One local retry for a transient API error. A reply carrying no audio is
	// NOT retried here — it is retryable at the resilience layer, which also
	// reaches the other vendor; retrying both places multiplies the round trips.
	for attempt := 0; attempt < 2; attempt++ {
		a.throttle.WaitForSlot()
		resp, err := a.geminiClient.Models.GenerateContent(ctx, a.ttsModel, contents, cfg)
		if err != nil {
			lastErr = err
			continue
		}
		var parts []*genai.Part
		for _, cand := range resp.Candidates {
			if cand.Content != nil {
				parts = append(parts, cand.Content.Parts...)
			}
		}
		pcm, rate, err := speechPCM(parts)
		if err != nil {
			return failed(fmt.Errorf("gemini tts: %w", err))
		}
		if len(pcm) == 0 {
			return failed(fmt.Errorf("gemini returned text, not speech: %w", llm.ErrNoAudioContent))
		}

		ogg, err := audio.EncodePCMToOggOpus(ctx, pcm, rate)
		if err != nil {
			return failed(err)
		}

		durationMs := audio.PCMDurationMs(pcm, rate)
		if durationMs < audio.MinClipMillis {
			// Encoder pads short clips with trailing silence to this length.
			durationMs = audio.MinClipMillis
		}
		result := &llm.SpeechResult{
			Audio:      ogg,
			MimeType:   "audio/ogg",
			DurationMs: durationMs,
			Model:      a.ttsModel,
		}
		if resp.UsageMetadata != nil {
			result.Usage.Input = int(resp.UsageMetadata.PromptTokenCount)
			result.Usage.Output = int(resp.UsageMetadata.CandidatesTokenCount)
		}
		return result, nil
	}
	return failed(fmt.Errorf("gemini tts: %w", lastErr))
}

// SubmitBatch submits a batch of text generation requests to the Gemini Batch API.
// Batches up to ~15 MB are sent as InlinedRequests; larger ones are uploaded as a JSONL file.
func (a *GoogleAdapter) SubmitBatch(ctx context.Context, batchID string, items []*llm.BatchSubmitItem) (string, error) {
	if len(items) == 0 {
		return "", fmt.Errorf("GoogleAdapter: batch is empty")
	}

	inlineRequests := make([]*genai.InlinedRequest, len(items))
	for i, it := range items {
		contents := a.contextToContents(it.Chat.GetMessages())
		config := a.buildGenerateConfig(it.Chat)
		inlineRequests[i] = &genai.InlinedRequest{
			Contents: contents,
			Config:   config,
			Metadata: map[string]string{"key": it.CustomID},
		}
	}

	data, err := json.Marshal(inlineRequests)
	if err != nil {
		return "", fmt.Errorf("GoogleAdapter: marshal inlined requests: %w", err)
	}

	var src *genai.BatchJobSource
	if len(data) <= inlineBatchSizeThreshold {
		src = &genai.BatchJobSource{
			InlinedRequests: inlineRequests,
		}
	} else {
		var buf bytes.Buffer
		for i, it := range items {
			lineReq := map[string]any{
				"contents": inlineRequests[i].Contents,
			}
			if c := inlineRequests[i].Config; c != nil {
				cfgMap := map[string]any{}
				if c.SystemInstruction != nil {
					lineReq["system_instruction"] = c.SystemInstruction
				}
				if c.MaxOutputTokens > 0 {
					cfgMap["max_output_tokens"] = c.MaxOutputTokens
				}
				if c.Temperature != nil {
					cfgMap["temperature"] = *c.Temperature
				}
				if c.TopP != nil {
					cfgMap["top_p"] = *c.TopP
				}
				if len(c.StopSequences) > 0 {
					cfgMap["stop_sequences"] = c.StopSequences
				}
				if c.Seed != nil {
					cfgMap["seed"] = *c.Seed
				}
				if c.ThinkingConfig != nil {
					cfgMap["thinking_config"] = map[string]any{"thinking_level": c.ThinkingConfig.ThinkingLevel}
				}
				if c.ResponseMIMEType != "" {
					cfgMap["response_mime_type"] = c.ResponseMIMEType
				}
				if c.ResponseSchema != nil {
					cfgMap["response_schema"] = c.ResponseSchema
				}
				if len(cfgMap) > 0 {
					lineReq["generation_config"] = cfgMap
				}
			}
			lineObj := map[string]any{
				"key":     it.CustomID,
				"request": lineReq,
			}
			lineBytes, err := json.Marshal(lineObj)
			if err != nil {
				return "", fmt.Errorf("GoogleAdapter: marshal jsonl line: %w", err)
			}
			buf.Write(lineBytes)
			buf.WriteByte('\n')
		}

		uploaded, err := a.geminiClient.Files.Upload(ctx, bytes.NewReader(buf.Bytes()), &genai.UploadFileConfig{
			MIMEType:    "jsonl",
			DisplayName: "batch-" + batchID,
		})
		if err != nil {
			return "", fmt.Errorf("GoogleAdapter: upload batch jsonl file: %w", err)
		}
		src = &genai.BatchJobSource{
			FileName: uploaded.Name,
		}
	}

	job, err := a.geminiClient.Batches.Create(ctx, a.model, src, &genai.CreateBatchJobConfig{
		DisplayName: "batch-" + batchID,
	})
	if err != nil {
		return "", fmt.Errorf("GoogleAdapter: create batch job: %w", err)
	}
	return job.Name, nil
}

// GetBatch polls the vendor for the batch job state.
func (a *GoogleAdapter) GetBatch(ctx context.Context, vendorJobID string) (*llm.BatchJobStatus, error) {
	job, err := a.geminiClient.Batches.Get(ctx, vendorJobID, nil)
	if err != nil {
		return nil, fmt.Errorf("GoogleAdapter: get batch job %s: %w", vendorJobID, err)
	}

	status := &llm.BatchJobStatus{
		State: mapJobState(job.State),
	}
	if job.CompletionStats != nil {
		status.DoneCount = int32(job.CompletionStats.SuccessfulCount)
		status.FailedCount = int32(job.CompletionStats.FailedCount)
		status.TotalCount = status.DoneCount + status.FailedCount + int32(job.CompletionStats.IncompleteCount)
	}
	if !job.EndTime.IsZero() {
		status.CompletedAt = &job.EndTime
	}
	if job.Error != nil {
		status.Error = job.Error.Message
	}
	return status, nil
}

func mapJobState(state genai.JobState) string {
	switch state {
	case genai.JobStatePending, genai.JobStateQueued:
		return "PENDING"
	case genai.JobStateRunning, genai.JobStateUpdating, genai.JobStateCancelling:
		return "RUNNING"
	case genai.JobStateSucceeded:
		return "SUCCEEDED"
	case genai.JobStateFailed:
		return "FAILED"
	case genai.JobStateCancelled:
		return "CANCELLED"
	case genai.JobStateExpired:
		return "EXPIRED"
	default:
		return "PENDING"
	}
}

// CancelBatch requests cancellation of the batch job at the vendor.
func (a *GoogleAdapter) CancelBatch(ctx context.Context, vendorJobID string) error {
	err := a.geminiClient.Batches.Cancel(ctx, vendorJobID, nil)
	if err != nil {
		var apiErr genai.APIError
		var apiErrPtr *genai.APIError
		if (errors.As(err, &apiErr) && apiErr.Status == "FAILED_PRECONDITION") ||
			(errors.As(err, &apiErrPtr) && apiErrPtr != nil && apiErrPtr.Status == "FAILED_PRECONDITION") {
			return nil
		}
		errLower := strings.ToLower(err.Error())
		if strings.Contains(errLower, "already") ||
			strings.Contains(errLower, "cancelling") ||
			strings.Contains(errLower, "canceling") ||
			strings.Contains(errLower, "failed_precondition") {
			return nil
		}
		return fmt.Errorf("GoogleAdapter: cancel batch job %s: %w", vendorJobID, err)
	}
	return nil
}

// FetchBatchResults retrieves results from either inlined responses or output file download.
func (a *GoogleAdapter) FetchBatchResults(ctx context.Context, vendorJobID string, items []*llm.BatchSubmitItem) ([]*llm.BatchItemResult, error) {
	job, err := a.geminiClient.Batches.Get(ctx, vendorJobID, nil)
	if err != nil {
		return nil, fmt.Errorf("GoogleAdapter: fetch batch job %s: %w", vendorJobID, err)
	}

	results := make([]*llm.BatchItemResult, len(items))
	for i, it := range items {
		results[i] = &llm.BatchItemResult{
			CustomID: it.CustomID,
		}
	}

	if job.State == genai.JobStateExpired {
		for i := range results {
			results[i].Error = &llm.BatchItemError{
				Code:    int32(codes.DeadlineExceeded),
				Reason:  "batch_expired",
				Message: "batch expired before completion",
			}
		}
		return results, nil
	}

	if job.State == genai.JobStateFailed && (job.Dest == nil || (len(job.Dest.InlinedResponses) == 0 && job.Dest.FileName == "")) {
		errMsg := "batch job failed"
		if job.Error != nil && job.Error.Message != "" {
			errMsg = job.Error.Message
		}
		for i := range results {
			results[i].Error = &llm.BatchItemError{
				Code:    int32(codes.Internal),
				Reason:  "vendor_error",
				Message: errMsg,
			}
		}
		return results, nil
	}

	// 1. Inlined responses
	if job.Dest != nil && len(job.Dest.InlinedResponses) > 0 {
		for i, inlineResp := range job.Dest.InlinedResponses {
			if i >= len(results) {
				break
			}
			it := items[i]
			if inlineResp.Error != nil {
				results[i].Error = &llm.BatchItemError{
					Code:    int32(codes.Internal),
					Reason:  "vendor_error",
					Message: inlineResp.Error.Message,
				}
				continue
			}
			if inlineResp.Response != nil {
				finishReason := genai.FinishReasonUnspecified
				if len(inlineResp.Response.Candidates) > 0 {
					finishReason = inlineResp.Response.Candidates[0].FinishReason
				}
				resp, parseErr := a.parseGenerateContentResponse(inlineResp.Response, finishReason, it.Chat.GetResponseSchema())
				if parseErr != nil {
					results[i].Error = mapItemError(parseErr)
				} else {
					results[i].Response = resp
				}
			}
		}
		return results, nil
	}

	// 2. Output file responses
	if job.Dest != nil && job.Dest.FileName != "" {
		f := &genai.File{DownloadURI: job.Dest.FileName, URI: job.Dest.FileName}
		data, err := a.geminiClient.Files.Download(ctx, genai.NewDownloadURIFromFile(f), nil)
		if err != nil {
			return nil, fmt.Errorf("GoogleAdapter: download batch results file %s: %w", job.Dest.FileName, err)
		}

		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)

		itemIndexByCustomID := make(map[string]int, len(items))
		for i, it := range items {
			itemIndexByCustomID[it.CustomID] = i
		}

		lineIdx := 0
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}

			var parsedLine struct {
				Key      string                         `json:"key"`
				CustomID string                         `json:"custom_id"`
				Response *genai.GenerateContentResponse `json:"response"`
				Error    *genai.JobError                `json:"error"`
			}
			if err := json.Unmarshal(line, &parsedLine); err == nil && (parsedLine.Response != nil || parsedLine.Error != nil) {
				idx := lineIdx
				k := parsedLine.Key
				if k == "" {
					k = parsedLine.CustomID
				}
				if k != "" {
					if targetIdx, ok := itemIndexByCustomID[k]; ok {
						idx = targetIdx
					}
				}
				if idx < len(results) {
					if parsedLine.Error != nil {
						results[idx].Error = &llm.BatchItemError{
							Code:    int32(codes.Internal),
							Reason:  "vendor_error",
							Message: parsedLine.Error.Message,
						}
					} else if parsedLine.Response != nil {
						finishReason := genai.FinishReasonUnspecified
						if len(parsedLine.Response.Candidates) > 0 {
							finishReason = parsedLine.Response.Candidates[0].FinishReason
						}
						resp, parseErr := a.parseGenerateContentResponse(parsedLine.Response, finishReason, items[idx].Chat.GetResponseSchema())
						if parseErr != nil {
							results[idx].Error = mapItemError(parseErr)
						} else {
							results[idx].Response = resp
						}
					}
				}
			} else {
				var directResp genai.GenerateContentResponse
				if err := json.Unmarshal(line, &directResp); err == nil && len(directResp.Candidates) > 0 {
					if lineIdx < len(results) {
						finishReason := directResp.Candidates[0].FinishReason
						resp, parseErr := a.parseGenerateContentResponse(&directResp, finishReason, items[lineIdx].Chat.GetResponseSchema())
						if parseErr != nil {
							results[lineIdx].Error = mapItemError(parseErr)
						} else {
							results[lineIdx].Response = resp
						}
					}
				}
			}
			lineIdx++
		}
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("GoogleAdapter: scan batch results jsonl: %w", err)
		}
		return results, nil
	}

	return results, nil
}

func mapItemError(err error) *llm.BatchItemError {
	if errors.Is(err, llm.ErrOutputTruncated) {
		return &llm.BatchItemError{
			Code:    int32(codes.FailedPrecondition),
			Reason:  "output_truncated",
			Message: err.Error(),
		}
	}
	return &llm.BatchItemError{
		Code:    int32(codes.Internal),
		Reason:  "vendor_error",
		Message: err.Error(),
	}
}

// CreateEmbeddings implements llm.EmbeddingAdapter for Google Gemini models.
func (a *GoogleAdapter) CreateEmbeddings(ctx context.Context, req *llm.EmbeddingRequest, userID string, meta map[string]string) (*llm.EmbeddingResult, error) {
	if a.geminiClient == nil {
		return nil, errors.New("GoogleAdapter: client not configured")
	}
	if len(req.Inputs) == 0 {
		return nil, errors.New("GoogleAdapter: no inputs provided")
	}

	contents := make([]*genai.Content, len(req.Inputs))
	var totalChars int
	for i, inp := range req.Inputs {
		contents[i] = genai.NewContentFromText(inp, "user")
		totalChars += len(inp)
	}

	var config *genai.EmbedContentConfig
	if req.Dimensions > 0 || req.InputType != "" {
		config = &genai.EmbedContentConfig{}
		if req.Dimensions > 0 {
			dim := int32(req.Dimensions)
			config.OutputDimensionality = &dim
		}
		if req.InputType != "" {
			switch strings.ToLower(req.InputType) {
			case "query":
				config.TaskType = "RETRIEVAL_QUERY"
			case "document":
				config.TaskType = "RETRIEVAL_DOCUMENT"
			default:
				config.TaskType = req.InputType
			}
		}
	}

	a.throttle.WaitForSlot()
	if ctx == nil {
		ctx = context.Background()
	}

	res, err := a.geminiClient.Models.EmbedContent(ctx, a.model, contents, config)
	if err != nil {
		return nil, err
	}

	result := &llm.EmbeddingResult{
		Model: a.model,
		Data:  make([]llm.EmbeddingItem, len(res.Embeddings)),
	}
	var totalTokens int
	for i, emb := range res.Embeddings {
		result.Data[i] = llm.EmbeddingItem{
			Index:  i,
			Values: emb.Values,
		}
		if emb.Statistics != nil && emb.Statistics.TokenCount > 0 {
			totalTokens += int(emb.Statistics.TokenCount)
		}
	}
	if totalTokens == 0 {
		totalTokens = totalChars / 4
		if totalTokens < 1 && totalChars > 0 {
			totalTokens = 1
		}
	}
	result.Usage = llm.TokensUsage{
		Input: totalTokens,
	}

	return result, nil
}

// geminiCacheRead is the cached part of promptTokenCount, which includes it.
// Context caches bill storage by time, not per token written, so there is no write.
func geminiCacheRead(cached, prompt int32) int {
	return int(min(max(cached, 0), prompt))
}
