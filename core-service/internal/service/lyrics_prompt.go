package service

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/makeasinger/api/internal/model"
)

// maxContextChars caps the lyrics of the song block (runes). Over it the
// sections farthest from the target lose their text first (spec 7 §3.3).
const maxContextChars = 8000

// Prompt markers; tests look for them.
const (
	topicHeader      = "What the song is about (from the songwriter):"
	songBlockHeader  = "The whole song, in order:"
	targetMark       = "<- WRITE THIS SECTION"
	emptyMark        = "(not written yet)"
	repeatChorusRule = "This song already has a written chorus. Repeat it for this chorus, word for word or nearly so, so the hook comes back."
	turkishGuidance  = `Write natural, spoken Turkish in the tradition of the great Turkish songwriters (Sezen Aksu, Teoman, Barış Manço, Cem Karaca, Aşık Veysel): plain words that hit hard, with a turn of phrase a listener repeats the next day.
Meter is hece ölçüsü: count syllables by vowels and keep every line of a section on the same count (7 or 8 for most songs, 11 for slow ballads).
Rhyme the Turkish way, but richly: do not rhyme on the same suffix line after line (-ine/-ine, -ada/-ada, -dım/-dım is the cheapest rhyme there is). Let the rhyme fall on the root of the word ("yalan / kalan", "rüzgâr / var"); a redif is welcome when the repeated word carries meaning.
Avoid phrases that sound translated from English, avoid forced inverted word order, and never invent words or break vowel harmony to make a rhyme.
Avoid worn phrases such as "kalbim yanıyor", "gözyaşlarım sel oldu", "sonsuza dek", "yalnızlık içinde"; say the feeling in a way nobody has said it before.`
)

var languageGuidance = map[model.Language]string{
	model.LanguageTR: turkishGuidance,
	model.LanguageEN: `Write natural, idiomatic English. Prefer concrete images over clichés; never pad a line just to land a rhyme.`,
	model.LanguageFR: `Écris un français naturel et chantable. Évite les tournures traduites de l'anglais et les rimes forcées.`,
}

// singabilityGuidance is the beginner-singer brief per language (spec 9 §3.3).
var singabilityGuidance = map[model.Language]string{
	model.LanguageTR: `Write for a beginner singer: short syllables, lines short enough to sing in one breath, a chorus that is easy to repeat. End held lines on open vowels a singer can stretch (a, e, ı, i). Put the highest, most emotional moment in the chorus.`,
	model.LanguageEN: `Write for a beginner singer: short syllables, lines short enough to sing in one breath, a chorus that is easy to repeat. End held lines on open vowels a singer can stretch (ah, oh, ay, ee). Put the highest, most emotional moment in the chorus.`,
	model.LanguageFR: `Écris pour un chanteur débutant : syllabes courtes, vers assez courts pour un seul souffle, refrain facile à reprendre. Termine les vers tenus sur des voyelles ouvertes (a, é, o, ou). Place le moment le plus haut et le plus fort dans le refrain.`,
}

// cueMarkRule teaches the model the three singing marks; parseCueLine strips them.
const cueMarkRule = `Singing marks (the app removes them and shows them to the singer as hints): put "~" right after a word whose last syllable is held long (at most one per line, on an open vowel); put "^" right before the word where the melody should rise (once or twice per section, at the emotional peak, usually in the chorus); put " | " between two words where the singer breathes inside a long line (a line end is already a breath). Never use these three characters anywhere else.`

func langName(language model.Language) string {
	switch language {
	case model.LanguageTR:
		return "Turkish"
	case model.LanguageFR:
		return "French"
	}
	return "English"
}

func buildSystemPrompt(language model.Language) string {
	return systemPrompt(language, `Always output your response as valid JSON in the exact format requested.
Do not include any text outside the JSON structure.`)
}

// buildStreamSystemPrompt is the system prompt of the streaming routes: the
// same writer brief, but plain lines instead of JSON.
func buildStreamSystemPrompt(language model.Language) string {
	return systemPrompt(language, `Output only the lyric lines, one per line, plain text. No title, no section labels, no numbering, no quotes, no explanation. Lines may carry the singing marks described above.`)
}

func systemPrompt(language model.Language, outputRule string) string {
	return fmt.Sprintf(`You are a %s lyricist who writes words to be sung, not read: a poet who is also a musician. Every line has to sit on the beat and feel good in the mouth, and the song has to move people.
What makes a lyric good, in order of importance:
- One idea that surprises: find the angle on the topic that nobody else would take (a small object that carries the whole story, a contradiction, a confession, a question the singer cannot answer). The first section you write sets this idea; every later section serves it.
- Image AND feeling: verses build a concrete scene, but they never stop at a list of actions. Each verse turns the scene into meaning by its last line (what this detail says about us, what the singer finally admits).
- A chorus that says the feeling out loud: the chorus is the emotional heart, not more description. Say what the singer feels, directly and in a fresh way, so the listener sings it back. Build it on a short hook phrase (2-4 words) that could be the song's title; open or close the chorus with it and repeat it.
- Figurative language: give every section at least one metaphor, personification or unexpected comparison that makes the listener see the familiar in a new way. Ordinary words, extraordinary combinations.
- Development: the story moves. A second verse goes somewhere new (later in time, deeper, a reversal, the other person's side); it never repeats the first verse's scene with new props. A bridge flips the point of view or reveals what was held back.
- Contrast: let one line be quiet and the next hit hard; mix a small detail with a big truth.
Craft rules:
- Meter: pick one syllable count for the section and keep every line on it (at most one syllable off).
- Rhyme: give the section a clear end-rhyme pattern (AABB, ABAB or AAxA) and keep it, with rhymes that feel earned, not forced.
- Flow: each line leads into the next, so the section is one continuous thought, not a list of separate statements.
- Voice: one person talks to one "you" in everyday speech, and one story runs through the whole song.
- Sound: repeat vowels and consonants inside lines, and end lines on syllables a singer can hold.
- If a line could be in any song, replace it. If a line only reports an action and says nothing, replace it.
Before answering, draft the section, then judge it: Is there one line a listener would quote? Does it make the reader feel something, not just see something? Does it say something the earlier sections have not? Sing it in your head against the meter and fix every line that stumbles, is flat, or breaks the rhyme. Give only the final version.
%s
%s
%s
%s`, langName(language), languageGuidance[language], singabilityGuidance[language], cueMarkRule, outputRule)
}

func buildGeneratePrompt(req *model.LyricsGenerateRequest, language model.Language) string {
	minLines, maxLines := sectionTarget(req.SectionType, req.LyricsContext)
	var b strings.Builder
	writeGenerateBody(&b, req, language, "Create 2 different draft versions. Each draft should have "+lineRange(minLines, maxLines)+" that fit the section type.")
	fmt.Fprintf(&b, `
Output a single JSON object with exactly one key, "drafts". Its value is an array of exactly 2 drafts; each draft is an array of %d-%d plain strings (one string per lyric line). Use only plain strings: no nested objects, no extra keys, no line numbers. Lines may carry the singing marks from the system prompt. Escape any double quote inside a line as \" or avoid it.
Example shape: {"drafts": [["line1","line2","line3","line4"], ["line1","line2","line3","line4"]]}`, minLines, maxLines)
	return b.String()
}

// buildStreamGeneratePrompt asks for one draft of plain lines; the context,
// the section guidance and the chorus rule are the sync prompt's.
func buildStreamGeneratePrompt(req *model.LyricsGenerateRequest, language model.Language) string {
	minLines, maxLines := sectionTarget(req.SectionType, req.LyricsContext)
	var b strings.Builder
	writeGenerateBody(&b, req, language, "Write one draft with "+lineRange(minLines, maxLines)+" that fit the section type.")
	return b.String()
}

// writeGenerateBody writes the part of the generate prompt both variants
// share; ask is the sentence that sets the number of drafts and lines.
func writeGenerateBody(b *strings.Builder, req *model.LyricsGenerateRequest, language model.Language, ask string) {
	fmt.Fprintf(b, "Generate lyrics for a %s song's %s section.\n", req.Genre, req.SectionType)
	writeFit(b, req.LyricsContext)
	fmt.Fprintf(b, "Vibes/mood (for you; turn them into images, do not write these words in the lyric): %s\n", strings.Join(req.Vibes, ", "))
	fmt.Fprintf(b, "Write ALL lyrics in %s, even if the vibes are given in another language.\n", langName(language))
	writeContext(b, req.LyricsContext, false)
	b.WriteString("\n" + ask + `
For a verse: set a concrete scene, move the story forward, and end on a line that turns the scene into meaning.
For a chorus: say the song's feeling out loud in a fresh, quotable way, built on the hook phrase; it is the line people sing back.
For a bridge: flip the point of view or reveal what the song held back.
For other sections: follow conventions of that section type.
`)
	if repeatsChorus(req.SectionType, req.LyricsContext) {
		b.WriteString(repeatChorusRule + "\n")
	}
}

func buildRewritePrompt(req *model.LyricsRewriteRequest, language model.Language) string {
	var b strings.Builder
	writeRewriteBody(&b, req, language)
	b.WriteString(`

Output as JSON: {"lines": ["line1","line2","line3","line4"]}. Lines may carry the singing marks from the system prompt.`)
	return b.String()
}

// buildStreamRewritePrompt is the rewrite prompt without the JSON format
// line; the stream system prompt asks for plain lines.
func buildStreamRewritePrompt(req *model.LyricsRewriteRequest, language model.Language) string {
	var b strings.Builder
	writeRewriteBody(&b, req, language)
	return b.String()
}

func writeRewriteBody(b *strings.Builder, req *model.LyricsRewriteRequest, language model.Language) {
	fmt.Fprintf(b, "Rewrite the following lyrics for a %s song's %s section.\n", req.Genre, req.SectionType)
	writeFit(b, req.LyricsContext)
	fmt.Fprintf(b, "Current vibes/mood: %s\n", strings.Join(req.Vibes, ", "))
	if req.Instructions != "" {
		fmt.Fprintf(b, "Specific instructions: %s\n", req.Instructions)
	}
	writeContext(b, req.LyricsContext, true)
	fmt.Fprintf(b, `
Current lyrics:
%s

Keep the meaning but rework it with the craft rules: one meter, a clear rhyme pattern, concrete images and lines that lead into each other.
%sWrite ALL lyrics in %s, translating them if the current lyrics are in another language.`, req.CurrentLyrics, keepLines(req.LyricsContext), langName(language))
}

// writeContext adds the topic, tempo and song blocks when the request has them.
func writeContext(b *strings.Builder, ctx model.LyricsContext, rewrite bool) {
	if ctx.Topic != "" {
		fmt.Fprintf(b, "\n%s\n%s\nEvery section of the song tells this story; keep it.\n", topicHeader, ctx.Topic)
	}
	if ctx.BPM != nil {
		fmt.Fprintf(b, "Tempo: %d BPM. Keep the lines short enough to sing at this tempo.\n", *ctx.BPM)
	}
	if block := songBlock(ctx, rewrite); block != "" {
		b.WriteString("\n" + block)
		b.WriteString("Continue what the written sections say: same story, same voice, same point of view. Do not copy their lines (except a repeated chorus).\n")
		if ctx.Topic == "" {
			b.WriteString("No topic was given: take it from the written sections.\n")
		}
	}
	writeHumLines(b, ctx.HumLines)
}

// songBlock lists the song's sections and marks the target. With
// skipTargetLyrics the target's own text is left out (a rewrite sends it
// as currentLyrics). Over maxContextChars the farthest sections lose their
// text first; on a tie the later section goes first.
func songBlock(ctx model.LyricsContext, skipTargetLyrics bool) string {
	if len(ctx.Song) == 0 || ctx.SectionIndex == nil {
		return ""
	}
	target := *ctx.SectionIndex
	texts := make([]string, len(ctx.Song))
	total := 0
	for i, s := range ctx.Song {
		if i == target && skipTargetLyrics {
			continue
		}
		texts[i] = strings.TrimSpace(s.Lyrics)
		total += utf8.RuneCountInString(texts[i])
	}
	order := make([]int, 0, len(ctx.Song))
	for i := range ctx.Song {
		if i != target {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		da, db := abs(order[a]-target), abs(order[b]-target)
		if da != db {
			return da > db
		}
		return order[a] > order[b]
	})
	for _, i := range order {
		if total <= maxContextChars {
			break
		}
		total -= utf8.RuneCountInString(texts[i])
		texts[i] = ""
	}

	var b strings.Builder
	b.WriteString(songBlockHeader + "\n")
	for i, s := range ctx.Song {
		fmt.Fprintf(&b, "%d. %s", i+1, s.Type)
		if s.Bars != nil {
			fmt.Fprintf(&b, " (%d bars)", *s.Bars)
		}
		switch {
		case i == target:
			b.WriteString(" " + targetMark + "\n")
		case texts[i] != "":
			b.WriteString(":\n" + indent(texts[i]) + "\n")
		default:
			b.WriteString(": " + emptyMark + "\n")
		}
	}
	return b.String()
}

// keepLines is the rewrite prompt's line-count rule.
func keepLines(ctx model.LyricsContext) string {
	if len(ctx.FitLines) > 0 {
		return fmt.Sprintf("Write exactly %s.\n", lineCount(len(ctx.FitLines)))
	}
	return "Maintain the same number of lines.\n"
}

func lineCount(n int) string {
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

// writeFit tells the model the exact line count and the syllables per line
// when the section has fitLines.
func writeFit(b *strings.Builder, ctx model.LyricsContext) {
	if len(ctx.FitLines) == 0 {
		return
	}
	counts := make([]string, len(ctx.FitLines))
	for i, n := range ctx.FitLines {
		counts[i] = strconv.Itoa(n)
	}
	fmt.Fprintf(b, "The section must have exactly %s, because its melody and timing are fixed. Syllables per line, in order: %s. Stay within a syllable or two of each count and do not add or drop a line.\n",
		lineCount(len(ctx.FitLines)), strings.Join(counts, ", "))
}

// sectionTarget is targetLines, except that fitLines fixes the count.
func sectionTarget(section model.SectionType, ctx model.LyricsContext) (min, max int) {
	if n := len(ctx.FitLines); n > 0 {
		return n, n
	}
	return targetLines(section, sectionBars(ctx))
}

// targetLines is the line count to ask for: from the bars when known
// (about two bars a line), else a range per section type.
func targetLines(section model.SectionType, bars *int) (min, max int) {
	if bars != nil {
		n := *bars / 2
		if n < 2 {
			n = 2
		}
		if n > 12 {
			n = 12
		}
		return n, n
	}
	switch section {
	case model.SectionIntro, model.SectionOutro, model.SectionPrechorus:
		return 2, 4
	case model.SectionVerse:
		return 6, 8
	case model.SectionChorus:
		return 4, 6
	case model.SectionBridge:
		return 4, 4
	}
	return 4, 8
}

func sectionBars(ctx model.LyricsContext) *int {
	if ctx.SectionIndex == nil || *ctx.SectionIndex < 0 || *ctx.SectionIndex >= len(ctx.Song) {
		return nil
	}
	return ctx.Song[*ctx.SectionIndex].Bars
}

// repeatsChorus: a chorus is being written while another chorus has text.
func repeatsChorus(section model.SectionType, ctx model.LyricsContext) bool {
	if section != model.SectionChorus || ctx.SectionIndex == nil {
		return false
	}
	for i, s := range ctx.Song {
		if i != *ctx.SectionIndex && s.Type == model.SectionChorus && strings.TrimSpace(s.Lyrics) != "" {
			return true
		}
	}
	return false
}

func lineRange(min, max int) string {
	if min == max {
		return fmt.Sprintf("%d lines", min)
	}
	return fmt.Sprintf("%d-%d lines", min, max)
}

func indent(s string) string {
	return "   " + strings.ReplaceAll(s, "\n", "\n   ")
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
