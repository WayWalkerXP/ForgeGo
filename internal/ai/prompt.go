package ai

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DefaultPromptPolicy is the shipped, user-editable metadata cleanup policy.
// It is seeded into prompt_revisions as v1 on first use; forge's JSON response
// protocol framing is appended separately so policy edits cannot break parsing.
const DefaultPromptPolicy = `You clean audiobook metadata so books shelve cleanly in an Audiobookshelf library.

Goals:
1. Strip publisher marketing fluff from title and album tags: "(Unabridged)", "[Unabridged]", "A Novel", "Book 1", "Volume 3", "Audio Edition", and series names stuffed into the title.
2. Put the series name in "series" and the book number (e.g. "1", "2.5") in "series_index". Do not duplicate the series name or book number in "album" or "title".
3. Keep "album" and "title" aligned to the clean book title for single-file audiobooks. Preserve meaningful subtitles in "subtitle".
4. Clean "author" and "narrator": remove role suffixes like "- Editor", "- Translator", "- Narrator", "Read by", or "Narrated by".
5. When Audible reference metadata is supplied and clearly matches this audiobook, prefer its canonical spelling for author, title, series, series_index, narrator, year, publisher, language, genre, and audible_asin.
6. If tags are bare or generic (e.g. title="Audiobook"), infer clean values from the filename, folder name, and Audible reference if available, and reflect uncertainty accurately in "confidence".
7. Only include fields in "changes" that actually need to be set or corrected. Omit fields that are already accurate or unknown.`

const protocolContract = `RESPONSE CONTRACT (MANDATORY):
Respond with a SINGLE valid JSON object matching this exact structure (no markdown fences, no commentary outside JSON):
{
  "forge_id": "<exact forge_id from input>",
  "confidence": 0.0 to 1.0,
  "reasoning": "<brief one-sentence rationale>",
  "changes": {
    "author": "<string, optional>",
    "title": "<string, optional>",
    "album": "<string, optional>",
    "subtitle": "<string, optional>",
    "series": "<string, optional>",
    "series_index": "<string, optional>",
    "narrator": "<string, optional>",
    "year": 2024,
    "genre": "<string, optional>",
    "publisher": "<string, optional>",
    "language": "<string, optional>",
    "audible_asin": "<10-char uppercase ASIN, optional>",
    "comment": "<book description/blurb, optional>"
  }
}
Rules:
- Omit any key in "changes" that does not need to change.
- Never set "author", "title", or "album" to an empty string.
- Never include newlines, control characters, or path separators in tag values.
- Use confidence >= 0.90 only when you are highly certain of every proposed field.`

// BuildMessages constructs the system and user messages for an AI provider call.
func BuildMessages(req CleanRequest) (systemPrompt string, userPrompt string) {
	policy := strings.TrimSpace(req.PromptPolicy)
	if policy == "" {
		policy = DefaultPromptPolicy
	}
	systemPrompt = policy + "\n\n" + protocolContract

	inputPayload := map[string]any{
		"forge_id":     req.ForgeID,
		"filename":     req.Filename,
		"folder_name":  req.FolderName,
		"current_tags": req.CurrentTags,
	}
	if req.LocalDurationSec > 0 {
		inputPayload["local_duration_sec"] = req.LocalDurationSec
	}
	if req.AudibleMatch != nil {
		desc := req.AudibleMatch.Description
		if len(desc) > 700 {
			desc = desc[:700]
		}
		matchCopy := *req.AudibleMatch
		matchCopy.Description = desc
		inputPayload["audible_reference"] = matchCopy
	}

	rawInput, _ := json.MarshalIndent(inputPayload, "", "  ")
	var b strings.Builder
	b.WriteString("Clean the metadata for this audiobook:\n")
	b.Write(rawInput)

	if strings.TrimSpace(req.RepairContext) != "" {
		fmt.Fprintf(&b, "\n\nPREVIOUS RESPONSE WAS REJECTED:\n%s\nPlease return a strictly valid JSON object fixing every issue above.", req.RepairContext)
	}
	return systemPrompt, b.String()
}
