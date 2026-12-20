package model

// Draft limits (spec 19 section 5.1).
const (
	DraftIdeaMaxRunes   = 500
	DraftLyricsMaxRunes = 5000
	DraftMaxLyricLines  = 96
	DraftTitleMaxRunes  = 40
	DraftMaxSections    = 12
	DraftMaxSectionLen  = 32
)

// Structure is the song length template the app offers.
type Structure string

const (
	StructureOneVerse    Structure = "one_verse"
	StructureSimple      Structure = "simple"
	StructureStandard    Structure = "standard"
	StructureExtended    Structure = "extended"
	StructureChorusFirst Structure = "chorus_first"
)

var ValidStructures = []Structure{
	StructureOneVerse, StructureSimple, StructureStandard, StructureExtended, StructureChorusFirst,
}

// Mood is the mood choice of the quick flow.
type Mood string

const (
	MoodSad       Mood = "sad"
	MoodEnergetic Mood = "energetic"
	MoodRomantic  Mood = "romantic"
	MoodDreamy    Mood = "dreamy"
)

var ValidMoods = []Mood{MoodSad, MoodEnergetic, MoodRomantic, MoodDreamy}

// DraftInstruments are the instruments the app offers (a draft never
// picks anything else).
var DraftInstruments = []Instrument{
	InstrumentDrums, InstrumentBass, InstrumentPiano, InstrumentGuitar, InstrumentSynth,
	InstrumentStrings, InstrumentBrass, InstrumentPercussion, InstrumentPads, InstrumentFX,
}

// SongDraftRequest is the body of POST /api/songs/draft: exactly one of
// Idea and Lyrics.
type SongDraftRequest struct {
	Idea     string   `json:"idea,omitempty"`
	Lyrics   string   `json:"lyrics,omitempty"`
	Language Language `json:"language"`
	Mood     Mood     `json:"mood"`
	// Structure is the length the user picked. Optional: absent, the AI
	// picks it (old clients).
	Structure Structure `json:"structure,omitempty"`
}

// DraftSection is one lyric section of a draft.
type DraftSection struct {
	Type  SectionType `json:"type"`
	Lines []string    `json:"lines"`
}

// Draft sources.
const (
	DraftSourceAI       = "ai"
	DraftSourceFallback = "fallback"
)

// SongDraft is the answer of POST /api/songs/draft. Sections is non-null
// exactly when the request carried lyrics.
type SongDraft struct {
	Title       string         `json:"title"`
	Genre       Genre          `json:"genre"`
	Structure   Structure      `json:"structure"`
	Instruments []Instrument   `json:"instruments"`
	Density     Density        `json:"density"`
	Groove      Groove         `json:"groove"`
	Sections    []DraftSection `json:"sections"`
	Source      string         `json:"source"`
}
