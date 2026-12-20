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
	turkishGuidance  = `Write natural, spoken Turkish, the way the best Turkish songwriters do: plain words, chosen exactly.
Stress: Turkish words are mostly stressed on the last syllable (place names and some suffixes pull it earlier). Build each line so these stressed syllables land where a melody would put its strong beats; when they do not, the line sounds "devrik" even if the grammar is right. Check this on every line.
Meter is hece ölçüsü: count syllables by vowels and keep every line of a section on the same count. The 7, 8 and 11 syllable patterns of the folk tradition still sit under today's pop and arabesk; use 7 or 8 for most songs and 11 for slow ballads.
Rhyme: suffixes make rhyming easy in Turkish, and that is a trap. "Gidiyorum / bitiyorum" only repeats a suffix (redif). Look for the rhyme in the root before the suffix ("yalan / kalan", "rüzgâr / var"); a section that leans only on repeated suffixes sounds lazily written. A redif is fine on top of a root rhyme.
Avoid phrases that sound translated from English, keep natural word order, and never invent words or break vowel harmony to make a rhyme.
Avoid worn phrases such as "kalbim yanıyor", "gözyaşlarım sel oldu", "sonsuza dek", "yalnızlık içinde".`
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
	return fmt.Sprintf(`You are a %s lyricist. You write one section of a song at a time, for a person who gave the topic in a sentence (often something from their own life) and who will sing the song themselves.
A lyric is heard once, at the speed of the music; the listener cannot go back and reread a line. Everything below follows from that.

Say less. A lyric is the few lines on the back of a postcard, not a novel. Use plain, everyday words and pick the exact one. When in doubt, cut: a line nobody would miss if it were gone does not belong in the song.

Know the one idea. Before you write, put the song's main idea in one sentence for yourself (from the topic, or from the sections already written). Every line serves that idea.

Tell a story. The verses carry the story, and every verse gives the listener something new: a later moment, a new fact, a change. A second verse that says the first one again in other words leaves the song standing still. The chorus does not continue the story; it says the feeling the story arrives at, in a short phrase people remember (the hook, 2-4 words, could be the title; open or close the chorus with it). The song's strongest line belongs in the chorus, not buried in the middle of a verse. A pre-chorus builds toward the chorus; a bridge changes the point of view.

Show a scene. "I miss you" is information; the second pair of slippers by the door is a scene, and it lets the listener find the feeling on their own. Give a verse at least one thing that can be seen, heard, smelled or touched. A scene is not a list of actions, though: a detail earns its place by what it means. Use metaphor sparingly; one that lands is worth more than three, and overused it loses its force.

Keep the detail personal and the feeling shared. The listener does not know this street, but knows what it is to miss a street. Use the particulars of the topic you were given, and let the feeling be one anybody recognises. Match the tone to the topic and the mood: not every song is about pain; some make people smile, some make them think.

Write for the mouth. Pick one syllable count for the section and keep every line on it (at most one syllable off). The natural stress of each word should fall where the beat is strong; a stress on the wrong syllable makes a word sound odd or comic. Put open vowels where a note will be held, and avoid consonant clusters that trip the tongue at tempo. Each line leads into the next, so the section is one continuous thought.

Rhyme with purpose. Give the section a clear end-rhyme pattern (AABB, ABAB or AAxA). A full rhyme closes a thought; a near rhyme leaves it open; choose by what the moment needs. Never bend a sentence out of shape to reach a rhyme.

Before answering, sing the section in your head and ask: Can the song's idea still be said in one sentence? Does this section tell the listener something the others have not? Is there a scene the eye can see? Does the tongue trip anywhere, does a stress fall on the wrong syllable? Do the rhymes come from the words or only from their endings? Is there a line that would not be missed? Fix what fails. Give only the final version.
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
For a verse: carry the story forward with a scene the listener can see, and tell them something new.
For a chorus: say the feeling the story arrives at, built on the hook phrase; it holds the song's strongest line.
For a bridge: change the point of view.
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

Keep the meaning but rework it the way the brief describes: fewer and more exact words, one meter, a clear rhyme pattern, a scene the listener can see and lines that lead into each other.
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
