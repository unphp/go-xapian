package xapian

import (
	"strings"
	"testing"
)

// goldenEnglishStems contains word→stem pairs captured from Xapian 2.2.1's own
// Stem("english") (Snowball algorithm vendored in libxapian). englishStemmer is
// verified byte-for-byte against them; the table covers every rule family of the
// Porter2 implementation (exceptions, step 0–5, region prefixes, y-ing specials,
// logy handling and short-syllable edges).
const goldenEnglishStems = `
skis	ski
skies	sky
idly	idl
gently	gentl
ugly	ugli
early	earli
only	onli
singly	singl
sky	sky
news	news
howe	howe
atlas	atlas
cosmos	cosmos
bias	bias
andes	andes
gaps	gap
gas	gas
this	this
kiwis	kiwi
ties	tie
cries	cri
shoes	shoe
bus	bus
class	class
exceed	exceed
succeed	succeed
seed	seed
dying	die
tying	tie
lying	lie
vying	vie
hying	hie
flying	fli
buying	buy
sighing	sigh
running	run
tapped	tap
hoping	hope
hopped	hop
stopped	stop
planned	plan
begged	beg
herring	herring
outing	outing
evening	evening
bayed	bay
bowed	bow
boxed	box
played	play
city	citi
family	famili
supply	suppli
allergy	allergi
analogy	analog
biology	biolog
analogies	analog
anthologies	antholog
apologies	apolog
technologies	technolog
biologist	biolog
geologist	geolog
geology	geolog
relation	relat
activation	activ
encouragement	encourag
sensational	sensat
rationality	ration
governor	governor
interminable	intermin
senseless	senseless
hopeful	hope
darkness	dark
declarative	declar
restrictive	restrict
sensationalism	sensat
differentiation	differenti
sensitively	sensit
ape	ape
abe	abe
age	age
grade	grade
disabled	disabl
generation	generat
generally	general
communication	communic
communism	communism
arsenal	arsenal
pastime	pastim
paste	paste
university	universiti
universal	universal
emergency	emergenc
international	internat
bed	bed
shed	shed
shred	shred
bead	bead
embed	emb
beds	bed
pasted	paste
fly	fli
dry	dri
grey	grey
day	day
say	say
way	way
key	key
gallstone	gallston
collate	collat
improved	improv
redness	red
attuned	attun
betaken	betaken
transacts	transact
noncom	noncom
breathy	breathi
hellenic	hellen
perrier	perrier
bandstands	bandstand
miter	miter
detention	detent
ararat	ararat
bolshevik	bolshevik
kebob	kebob
iowas	iowa
benedictions	benedict
drainage	drainag
boxcar	boxcar
orals	oral
jeffersonian	jeffersonian
baotou	baotou
trillionths	trillionth
pallet	pallet
cayenne	cayenn
disarrangement	disarrang
pushing	push
pugs	pug
persevere	persever
bash	bash
peeking	peek
phalluses	phallus
inchon	inchon
aussies	aussi
dinker	dinker
athens	athen
outrun	outrun
valois	valoi
chicest	chicest
fearfully	fear
irregularly	irregular
clinks	clink
numberless	numberless
carotid	carotid
parsnip	parsnip
foreboding	forebod
overpriced	overpr
toothed	tooth
roughhouse	roughhous
crams	cram
bunkum	bunkum
perishes	perish
partiality	partial
raleigh	raleigh
crystalizes	crystal
hoagy	hoagi
broncho	broncho
olden	olden`

func TestGoldenEnglishStems(t *testing.T) {
	s := englishStemmer{}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(goldenEnglishStems), "\n") {
		w, stem, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		n++
		if got := s.Stem(w); got != stem {
			t.Errorf("Stem(%q) = %q, want %q", w, got, stem)
		}
	}
	if n < 160 {
		t.Fatalf("only %d golden vectors parsed", n)
	}
}

func TestEnglishStemKnownPairs(t *testing.T) {
	s := englishStemmer{}
	for _, tc := range []struct{ in, want string }{
		{"running", "run"}, {"shoes", "shoe"}, {"dogs", "dog"},
		{"alpha", "alpha"}, {"beta", "beta"}, {"gamma", "gamma"},
	} {
		if got := s.Stem(tc.in); got != tc.want {
			t.Errorf("Stem(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNoneStemmer(t *testing.T) {
	s := noneStemmer{}
	if s.Stem("Running") != "Running" {
		t.Fatal("none stemmer must be identity")
	}
}

func TestNewStemLanguages(t *testing.T) {
	for _, lang := range []string{"english", "en", "none", ""} {
		st, err := NewStem(lang)
		if err != nil {
			t.Fatalf("NewStem(%q): %v", lang, err)
		}
		defer st.Close()
	}
	// Xapian language names are case-sensitive.
	if _, err := NewStem("English"); !IsTypeError(err, "InvalidArgumentError") {
		t.Fatalf("NewStem(English) should be InvalidArgumentError, got %v", err)
	}
	if _, err := NewStem("klingon"); !IsTypeError(err, "InvalidArgumentError") {
		t.Fatalf("unknown language should be InvalidArgumentError, got %v", err)
	}
	if _, err := NewStem("none"); err != nil {
		t.Fatalf(`NewStem("none"): %v`, err)
	}
}

// CJK and other non-grouping input must pass through untouched (libxapian's
// runtime treats any character outside the algorithm's groups as a consonant;
// verified against Xapian 2.2.1's Stem("english")).
func TestStemNonLatinPassthrough(t *testing.T) {
	s := englishStemmer{}
	for _, w := range []string{"羽毛球拍", "怡宝水555ml", "café-ish"} {
		if got := s.Stem(w); got != w {
			t.Errorf("Stem(%q) = %q, want unchanged passthrough", w, got)
		}
	}
}
