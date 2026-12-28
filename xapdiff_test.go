package xapian

// Differential harness against libxapian: builds a deterministic glass corpus
// and runs a query corpus, writing results in the same textual format as the
// native reference tool so the two outputs can be diffed.  Skipped unless
// XAPIAN_DIFF_OUT is set (see docs/TECHNICAL.md §8).
//
//	XAPIAN_DIFF_MODE=build XAPIAN_DIFF_DB=/tmp/db XAPIAN_DIFF_QUERIES=/tmp/q.txt go test -run TestXapianDifferential
//	XAPIAN_DIFF_MODE=run   XAPIAN_DIFF_DB=/tmp/db XAPIAN_DIFF_QUERIES=/tmp/q.txt XAPIAN_DIFF_OUT=/tmp/go.txt go test -run TestXapianDifferential
// 针对 libxapian 的差分测试框架：构建一个确定性的 glass 语料库并运行一个
// 查询语料库，以与原生参考工具相同的文本格式写出结果，以便对两个输出进行
// diff。除非设置了 XAPIAN_DIFF_OUT，否则跳过（见 docs/TECHNICAL.md §8）。

import (
	"bufio"
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func diffDescribe(n *queryNode) string {
	if n == nil {
		return ""
	}
	term := func(t string) string {
		// Xapian's description_append: no quoting, only \xNN escapes for
		// control characters, backslash and DEL.
		// Xapian 的 description_append：不加引号，只对控制字符、反斜杠和 DEL
		// 使用 \xNN 转义。
		if t == "" {
			return "<alldocuments>"
		}
		var b strings.Builder
		for i := 0; i < len(t); {
			r, size := utf8.DecodeRuneInString(t[i:])
			if r == utf8.RuneError && size == 1 {
				// Invalid byte (strict_deref yields it with the top bit set).
				// 无效字节（strict_deref 会以最高位被置位的形式返回它）。
				fmt.Fprintf(&b, "\\x%02x", t[i])
				i++
				continue
			}
			if r >= ' ' && r != '\\' && r != 127 {
				b.WriteRune(r)
			} else {
				fmt.Fprintf(&b, "\\x%02x", r)
			}
			i += size
		}
		return b.String()
	}
	switch n.op {
	case opTerm:
		d := term(n.term)
		if n.pos != 0 {
			d += "@" + strconv.Itoa(int(n.pos))
		}
		return d
	case OpAnd:
		return branch(n, " AND ", 0)
	case OpOr:
		return branch(n, " OR ", 0)
	case OpAndNot:
		return branch(n, " AND_NOT ", 0)
	case OpXor:
		return branch(n, " XOR ", 0)
	case OpAndMaybe:
		return branch(n, " AND_MAYBE ", 0)
	case OpFilter:
		return branch(n, " FILTER ", 0)
	case OpNear, OpPhrase:
		w := uint64(n.distance) + uint64(len(n.sub))
		if w > math.MaxUint32 {
			w = math.MaxUint32
		}
		op := " NEAR "
		if n.op == OpPhrase {
			op = " PHRASE "
		}
		return branch(n, op, int(w))
	case OpEliteSet:
		return branch(n, " ELITE_SET ", 0)
	case OpSynonym:
		if len(n.sub) == 1 {
			return "(SYNONYM " + diffDescribe(n.sub[0]) + ")"
		}
		return branch(n, " SYNONYM ", 0)
	case OpValueRange, OpValueGe, OpValueLe:
		name := map[QueryOp]string{OpValueRange: "VALUE_RANGE", OpValueGe: "VALUE_GE", OpValueLe: "VALUE_LE"}[n.op]
		switch n.op {
		case OpValueRange:
			return name + " " + strconv.Itoa(int(n.slot)) + " " + term(n.value) + " " + term(n.value2)
		case OpValueGe:
			return name + " " + strconv.Itoa(int(n.slot)) + " " + term(n.value)
		default:
			return name + " " + strconv.Itoa(int(n.slot)) + " " + term(n.value)
		}
	case OpScaleWeight:
		f := strconv.FormatFloat(n.scale, 'g', -1, 64)
		if f == "0" {
			f = "0"
		}
		return f + " * " + diffDescribe(n.sub[0])
	case OpWildcard:
		// Right truncation carries a trailing '*' in this package's nodes;
		// libxapian's description omits it (Query(OP_WILDCARD, "run") = "run*").
		// 右截断在本包的节点中带有一个尾随 '*'；libxapian 的描述会省略它
		// （Query(OP_WILDCARD, "run") = "run*"）。
		pat := n.term
		if strings.HasSuffix(pat, "*") && !strings.ContainsAny(pat[:len(pat)-1], "*?") {
			pat = pat[:len(pat)-1]
		}
		return "WILDCARD SYNONYM " + term(n.prefix+pat)
	case OpEditDistance:
		d := "EDIT_DISTANCE SYNONYM " + term(n.prefix+n.term) + "~" + strconv.Itoa(int(n.distance))
		if n.prefix != "" {
			d += " fixed_prefix_len=" + strconv.Itoa(len(n.prefix))
		}
		return d
	}
	return fmt.Sprintf("?(%d)", n.op)
}

func branch(n *queryNode, op string, param int) string {
	var b strings.Builder
	b.WriteByte('(')
	for i, s := range n.sub {
		if i > 0 {
			b.WriteString(op)
			if param != 0 {
				b.WriteString(strconv.Itoa(param))
				b.WriteByte(' ')
			}
		}
		b.WriteString(diffDescribe(s))
	}
	b.WriteByte(')')
	return b.String()
}

func TestXapianDifferential(t *testing.T) {
	mode := os.Getenv("XAPIAN_DIFF_MODE")
	if mode == "" {
		t.Skip("set XAPIAN_DIFF_MODE=build|run to run the libxapian differential harness")
	}
	switch mode {
	case "build":
		diffBuildCorpus(t, os.Getenv("XAPIAN_DIFF_DB"), os.Getenv("XAPIAN_DIFF_QUERIES"))
	case "run":
		diffRunCorpus(t, os.Getenv("XAPIAN_DIFF_DB"), os.Getenv("XAPIAN_DIFF_QUERIES"), os.Getenv("XAPIAN_DIFF_OUT"))
	case "split":
		// XAPIAN_DIFF_DB=<src>: XAPIAN_SPLIT=<a>,<b>: copy the source's
		// documents (data, values, terms with wdf and positions) into two
		// glass shards, every third document going to the second.
		// XAPIAN_DIFF_DB=<src>：XAPIAN_SPLIT=<a>,<b>：将源数据库的文档（数据、
		// 值、带 wdf 和位置的词项）复制到两个 glass 分片中，每第三个文档进入
		// 第二个分片。
		diffSplitCorpus(t, os.Getenv("XAPIAN_DIFF_DB"), strings.Split(os.Getenv("XAPIAN_SPLIT"), ","))
	}
}

// diffNatCheck runs the native xapian-check on dbdir after stage and logs
// a summary (a debugging aid while porting the write side).
// diffNatCheck 在 stage 之后对 dbdir 运行原生 xapian-check 并记录摘要（移植
// 写侧时的调试辅助）。
func diffNatCheck(t *testing.T, dbdir string, stage int) {
	out, err := exec.Command("/data/work/xapian/xapian-verify/native-tools/xapian-check", dbdir).CombinedOutput()
	var bad []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "document id") || strings.HasPrefix(l, "termfreq") || strings.HasPrefix(l, "collfreq") || strings.Contains(l, "doesn't") || strings.HasPrefix(l, "error") {
			bad = append(bad, l)
		}
	}
	t.Logf("NATCHK stage %d: %d bad err=%v", stage, len(bad), err)
	for i, l := range bad {
		if i >= 6 {
			break
		}
		t.Logf("NATCHK   %s", l)
	}
}

// diffSplitCorpus copies a glass database into two shards so that a
// multi-database can be compared with libxapian's add_database.
// diffSplitCorpus 将 glass 数据库复制到两个分片，以便将多数据库与 libxapian
// 的 add_database 进行比较。
func diffSplitCorpus(t *testing.T, src string, dsts []string) {
	if len(dsts) != 2 {
		t.Fatal("XAPIAN_SPLIT must list two directories")
	}
	in, err := OpenGlass(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	outs := make([]*Database, 2)
	for i, d := range dsts {
		if err := os.RemoveAll(d); err != nil {
			t.Fatal(err)
		}
		outs[i], err = CreateGlass(d)
		if err != nil {
			t.Fatal(err)
		}
		defer outs[i].Close()
	}
	n, _ := in.DocCount()
	for did := uint32(1); did <= uint32(n); did++ {
		rec, err := in.st.GetDoc(did)
		if err != nil {
			t.Fatal(err)
		}
		if rec == nil {
			continue
		}
		dp := in.st.(docTermsProvider)
		terms, err := dp.DocTerms(did)
		if err != nil {
			t.Fatal(err)
		}
		for i := range terms {
			terms[i].Pos, _ = in.st.(positionLister).Positions(did, terms[i].Term)
		}
		rec.DocID = 0
		shard := 0
		if did%3 == 0 {
			shard = 1
		}
		if _, err := outs[shard].st.Add(rec, terms); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range outs {
		if err := o.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("split %d documents into %s and %s", n, dsts[0], dsts[1])
}

var diffRnd = rand.New(rand.NewSource(42))

func diffPick(list []string) string { return list[diffRnd.Intn(len(list))] }

var diffAuthors = []string{"smith", "jones", "brown", "wilson", "taylor", "davies", "evans",
	"thomas", "roberts", "walker", "wright", "robinson", "thompson", "white", "hughes",
	"edwards", "green", "hall", "wood", "harris", "clarke", "baker", "turner", "hill",
	"scott", "young", "morris", "moore", "clark", "lewis"}

var diffCats = []string{"drinks", "snacks", "dairy", "bakery", "produce", "meat", "seafood",
	"frozen", "canned", "household", "personal", "pet", "baby", "electronics", "toys"}

var diffCjk = []string{
	"怡宝 矿泉水 555ml 瓶装 饮用 纯净水",
	"农夫山泉 饮用 天然水 550ml",
	"百岁山 矿泉水 348ml x 24瓶 整箱",
	"可口可乐 汽水 碳酸 饮料 330ml 罐装",
	"康师傅 冰红茶 500ml 茶饮料",
	"统一 鲜橙多 果汁 橙汁 450ml",
	"王老吉 凉茶 植物 饮料 310ml",
	"红牛 维生素 功能 饮料 250ml",
	"伊利 纯牛奶 250ml x 24盒 整箱",
	"蒙牛 纯牛奶 250ml 16盒",
	"三元 极致 有机 纯牛奶 250ml",
	"光明 优倍 鲜牛奶 950ml",
	"旺仔 牛奶 245ml 复原 乳",
	"养乐多 活菌 型 乳酸 菌 饮料 100ml x 30",
	"味全 活性 乳酸 菌 原味 100ml",
}

// diffVocab is a fixed word list with plenty of morphology so stemming and
// diffOpenDatabase opens one glass database, or several combined with
// AddDatabase when dbdir is a colon-separated list (the harness's multi-
// database mode, mirroring Xapian::Database::add_database).
// diffVocab 是一份包含大量词形变化的固定词表，以便词干化和
// diffOpenDatabase 打开一个 glass 数据库，或者当 dbdir 是冒号分隔的列表时，
// 打开用 AddDatabase 组合的多个数据库（该框架的多数据库模式，对应
// Xapian::Database::add_database）。
func diffOpenDatabase(dbdir string) (*Database, error) {
	dirs := strings.Split(dbdir, ":")
	if len(dirs) == 1 {
		return OpenGlass(dbdir)
	}
	db, err := NewDatabase()
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		sh, err := OpenGlass(d)
		if err != nil {
			db.Close()
			return nil, err
		}
		if err := db.AddDatabase(sh); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

// phrases are exercised deterministically on both sides.
// 短语在两侧都被确定性地演练。
var diffVocab = strings.Fields(`
running runs run runner study studies studying happy happiness search searching engine engines
index indexing database query queries rank ranking relevance term terms weight weighting letter letters
general generality generous generate generation organic organization organize organized organizing organizer
agreement agrees agreed agreeing agree disability able ability disable enabled enabling enable enables
love loves loved loving lovely dying lying flying skiing going doing singing sing sky skies ski skis news
thesis theses analysis analyses cook cooked cooking cookery cooker cookbook book books booked booking bookings
brewer brewery brewing brewed brew casino player played playful playground platform python golang java rust
carbon nitrogen oxygen hydrogen water mineral spring apple banana cherry grape grapes orange lemon peach peaches
quick quickly fast faster fastest slow slowly slowest price prices pricing priced cheap cheaper cheapest expensive
bottle bottled bottles bottling label labeled labels labeling shipping shipment ship shipped ships delivery deliver
delivered delivers warehouse store storage stored stock stocks stocked special specialist speciality specialized
specification specified united union university universal universe computer computing compute computes computed
computation computational relation related relating relative relatively consign consignment consignments consigned
design designed designer designers designing designs assign assignment assignments assigned wheel wheels wheeled
wheeling bus buses busing business businesses busy busily cried cries cry crying tried tries try trying dry dried
dries drying voyage voyages argue argued argues arguing argument arguments issue issues issuing issued tomb tombs
climb climbs climbed climbing bomb bombs bombed bombing plumb plumber plumbing number numbers numbered numbering
numberings outnumber humber member members membership remember remembered remembering remembers bud buds buddy
buddies budget budgets credit credits credited credit accreditation ed eds bed beds bedding embed embedded embedding
red reds reddish redden shred shreds shredded shredding spread spreads spreading breed breeds breeding bred greed
greedy freed freedom need needs needed needing needy feed feeds feeding fed speed speeds speeding speedy proceed
proceeds proceeded proceeding proceedings exceed exceeds exceeded succeed succeeds succeeded succeeding bleed
bleeding bled sled sleds fled flee flees fleeing fleet fleets sweet sweetness meet meets meeting meetings met
street streets sheet sheets bet bets betting better bettering letter lettering letters litter litters littered
littering sitter sitting sits sat set sets setting settings settle settled settling settlement settlements settee
mat mate mates mated mating matters matter mattered mattering matrix matrices father fathers fatherly fatherhood
feather feathers feathered feathering weather weathers weathered heather leather leathers leathery bother bothers
bothered bothering brother brothers brotherly brotherhood mother mothers motherly motherhood other others another
smother smothers smothered smothering tonight midnight light lights lighted lighting lightly flight flights
delight delights delighted delightful slight slightly slights alight blight blights might right rights rightly
righteous bright brightly brighter brightest fight fights fighting fighter fighters night nights nightly knight
knights sight sights sighting insight insights tight tightly tighten tighter tightest fright frighten frightful
eight eighteen eighty weight weights weighted weighty height heights yesterday sister sisters sisterly mister
filter filters filtered filtering filtrate master masters mastered mastering masterful disaster disasters
disastrous blister blisters lister meter meters metered metering parameter parameters thermometer thermometers
barometer speedometer diameter diameters center centers centered centering centrist centrism litre litres liter
liters literary literacy literature illiterate iterate iterates iterated iteration iterative reiterate fish
fishes fished fishing fisher fishery fisherman selfish unselfish stylish childish establish establishes
established establishing abolish abolishes abolished abolishing abolition publish publishes published publishing
publisher publishers republic republican republicans public publicly publicity publicize publishable finish
finishes finished finishing finisher polish polishes polished polishing polisher punish punishes punished punishing
punishment astonish astonished astonishing astonishment vanish vanishes vanished vanishing varnish varnished
varnishes garnish garnished garnishes extinguish extinguished extinguisher distinguish distinguished distinguishing
shameful ashamed shame fame famed famous infamous defame defamed nickname nicknames surname surnames namely unnamed
naming names named name games gamed gaming gamble gambler gambling gambled tame tamed tamely tameness untamed frame
frames framed framing framework frameworks acclaim acclaims acclaimed claim claims claimed claiming disclaim
disclaimer disclaimers exclaim exclaimed exclaiming proclaim proclaimed proclaiming proclamation aim aims aimed
aiming aimless maim maimed maiming lame lames lamed lamely lameness untamed blame blames blamed blaming blameless
same sameness shameless came become becomes became becoming welcome welcomes welcomed welcoming frock frocks rock
rocks rocked rocking rocky shock shocks shocked shocking clock clocks clocked locking lock locks locked locking
block blocks blocked blocking blocker blockers smock smocks dock docks docked docking dockyard hock hocks mock
mocks mocked mocking mockery knock knocks knocked knocking flock flocks flocked flocking crock crocks crockery
pocket pockets pocketed pocketing rocket rockets rocketed rocketing socket sockets bucket buckets bucketed bucketing
market markets marketed marketing supermarket basket baskets blanket blankets ticket tickets jacket jackets packet
packets racket rackets cricket wick wicks wicked pick picks picked picking picky kick kicks kicked kicking flick
flicks flicked flickering slick click clicks clicked clicking bricks trick tricks tricked tricking tricky stick
sticks stuck sticky sticking tick ticks ticked ticking politic politics political politically politician
politicians policy policies police polices policed policing politeness impolite meteor metric metrics metrical
symmetric asymmetric geometric geometry geometrical barometric econometric econometrics electric electrical
electricity electrician electronic electronics electronically acoustic acoustics acoustically classic classical
classically classics classification comic comical comically comics comedic economic economical economically
economics economist economists atomic atomically atomics cosmic cosmically ceramic ceramics dramatic dramatically
dramatics melodramatic melodramatics schematic schematics automatic automatically automatics quadratic quadratics
cellar cellars collar collars collared dollar dollars scholar scholars scholarly scholarship pillar pillars
caterpillar caterpillars stellar interstellar circular circulars circularly circulate circulated circulates
circulating circulation particular particulars particularly particularity peculiar peculiarly peculiarity
peculiarities popular popularly popularity populate populated populating population populations regular regularly
regularity regulars irregular irregularly irregularity irregularities singular singularly singularity
singularities triangular triangularly angular angularity bang bangs banged banging sang sing sings sang sung singing
ringer brings bring brought bringing thing things something anything everything nothing wing wings winged winging
king kings kingly kingdom kingdoms parking parks park parked dark darkness darker darkest mark marks marked
marking marker markers remark remarks remarked remarkable remarkably benchmark benchmarks trademark trademarks
danish spanish english british polish foolish stylish journalist journalists journalism typist typists typing
cycle cycles cycled cycling cyclist cyclists bicycle bicycles tricycle motorcycle motorcycles recycle recycled
recycling icicle icicles client clients clientele silent silently silence violent violently violence excellent
excellence excel excels excelled excelling accelerate accelerated accelerates accelerating acceleration
decelerate deceleration incident incidents incidental incidently coincident coincidental coincidentally
coincidence confident confidently confidence trident strident stridently resident residents residence residences
residency president presidents presidential presidency dissident dissidents dissidence assiduous assiduously
arduous arduously monstrous monstrously advantageous advantageously courageous courageously outrageous
outrageously gorgeous gorgeously bulbous bulbously thunderous thunderously cumberous cumbersome cumbersomely
wondrous wondrously nervous nervously nervousness famously infamously previous previously obvious obviously
obviousness serious seriously seriousness various variously curious curiously curiousness spurious spuriously
furious furiously glorious gloriously laborious laboriously luxurious luxuriously notorious notoriously
industrious industriously injurious injuriously delirious deliriously grievous grievously hideous hideously
piteous piteously plenteous plenteously righteous righteously simultaneous simultaneously spontaneous
spontaneously instantaneous instantaneously miscellaneous miscellaneously heterogeneous heterogeneously
homogeneous homogeneously concise concisely conciseness precise precisely preciseness precision excise excised
excises excising incise incised incises incising incisor incisors revise revised revises revising revision
revisions reviser revisers supervise supervised supervises supervising supervisor supervisors supervision
advise advised advises advising adviser advisers advisor advisors advisory advice devise devised devises devising
deviser device devices improvise improvised improvises improvising improvisation improviser televise televised
televises televising television compromise compromised compromises compromising demise demised demises premise
premises premised premising promise promises promised promising promiser surmise surmised surmises surmising
disguise disguised disguises disguising praise praised praises praising appraise appraised appraises appraising
appraisal appraisals appraiser mispraise raiser raised raises raising raise rise rises risen rising riser arise
arises arose arisen arising comprise comprises comprised comprising enterprise enterprises enterprising
enterprisingly prize prizes prized prizing apprise apprised apprises apprising surprise surprised surprises
surprising surprisingly emprise imprise noise noises noisy noisily noisiness poise poised poises poising turquoise
bruit bruits fruit fruits fruited fruiting fruitful fruitfully fruitfulness fruitless fruitlessly fruitlessness
recruit recruits recruited recruiting recruitment recruitments circuit circuits circuitous circuitously
circuitousness pursuit pursuits pursue pursued pursues pursuing pursuer pursuers suit suits suited suiting
suitable suitably suitability unsuitable lawsuit lawsuits swimsuit swimsuits suitcase suitcases nuisance
nuisances bluish lavender lavenders calendar calendars render renders rendered rendering renderer renderers
surrender surrenders surrendered surrendering tender tenders tendered tendering tenderly tenderness tenderizer
lender lenders lending gender genders calender calendering bender benders blender blenders fender fenders sender
senders sending send sends sent spend spends spent spending spender spenders depend depends depended depending
dependent dependents dependence dependable dependably independent independently independence interdependent
interdependence append appends appended appending appendix appendixes appendices suspended suspends suspend
suspending suspender suspenders suspension suspensions expend expends expended expending expenditure expenditures
impending impends impended attend attends attended attending attendant attendants attendance extend extends
extended extending extension extensions extensive extensively intend intends intended intending intention
intentions intentional intentionally contend contends contended contending contender contenders pretend pretends
pretended pretending pretense pretenses distend distends distended distending portend portends portended
portending superintend superintends superintended superintending superintendent superintendents superintendence
bend bends bended bent bending bender benders unbend unbends unbent unbending offend offends offended offending
offense offenses offensive offensively defend defends defended defending defendant defendants defender
defenders defense defenses defensible defensibility fend fends fended fending mending mend mends mended amend
amends amended amending amendment amendments emend emends emended emending commend commends commended
commending commendable commendation recommend recommends recommended recommending recommendation
recommendations trend trends trended trending trendy trendiness upward downward forward backward afterward
afterwards awkward awkwardly awkwardness wayward waywardly leeward windward ward wards warded warding warden
wardens wardrobe wardrobes hardware software ware wares warehousing warehouse aware awareness unaware beware
square squares squared squaring squarish esquire esquires inquire inquires inquired inquiring inquiry inquiries
enquire enquires enquired enquiring enquiry enquiries require requires required requiring requirement
requirements acquire acquires acquired acquiring acquisition acquisitions conquer conquers conquered
conquering conquest conquests conqueror conquerors glitter glitters glittered glittering glittery bitter
bitterly bitterness bitterer bitterest bitters butter butters buttered buttering buttery cutter cutters
cutting gutter gutters guttered guttering mutter mutters muttered muttering flutter flutters fluttered
fluttering stutter stutters stuttered stuttering stutterer putter putters puttered puttering jitter jitters
jittery jittering sitters fitting fit fits fitted fitness unfit benefit benefits benefited benefiting profit
profits profited profiting profitable profitably nonprofit forfeit forfeits forfeited forfeiting forfeiture
transit transits transited transiting transition transitions babysit babysits babysat babysitting babysitter
visit visits visited visiting visitor visitors visitation resit resits resat resitting suites suite institute
institutes instituted instituting institution institutions substitute substitutes substituted substituting
substitution substitutions constitute constitutes constituted constituting constitution constitutional
constitutionally unconstitutional destitute destitution attribute attributes attributed attributing
attribution attributions contribute contributes contributed contributing contribution contributions
contributor contributors distribute distributes distributed distributing distribution distributions
distributor distributors restitute restitution prostitute prostitutes prostituted prostituting prostitution
test tests tested testing tester testers testify testified testifies testifying testimony attest attests
attested attesting attestation contest contests contested contesting contester detest detests detested
detesting protest protests protested protesting protester protesters protestation latest latter latterly
lettered hatter hatters chatter chatters chattered chattering chatterbox shatter shatters shattered
shattering scatter scatters scattered scattering flatter flatters flattered flattering flattery clatter
clatters clattered clattering batter batters battered battering battery batteries pattern patterns
patterned patterning western westerner westerners eastern easterner easterners southern northern
northerner northerners southerner southerners`)

func diffWords(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		w := diffPick(diffVocab)
		if diffRnd.Intn(20) == 0 {
			w = strings.ToUpper(w[:1]) + w[1:]
		}
		if diffRnd.Intn(30) == 0 {
			w += ","
		}
		if diffRnd.Intn(50) == 0 {
			w = w + "-" + diffPick(diffVocab)
		}
		if diffRnd.Intn(40) == 0 {
			w = diffPick([]string{"don't", "can't", "o'clock", "AT&T", "U.S.A.", "3.14", "x86_64",
				"e.g.", "hello@example.com", "C++", "T-shirt", "co-op"})
		}
		b.WriteString(w)
	}
	return b.String()
}

func diffQueries() []string {
	var q []string
	add := func(s string) { q = append(q, s) }
	add("running")
	add("run")
	add("running OR runs")
	add("running runs run")
	add("quick AND fast")
	add("quick OR fast")
	add("quick NOT fast")
	add("quick AND NOT fast")
	add("quick AND maybe fast")
	add("quick XOR fast")
	add("quick FILTER fast")
	add("(quick OR fast) AND cheap")
	add("F1|-quick")
	add("F1|+quick fast")
	add("F1|quick -fast cheap")
	add("F1|NOT quick")
	add("F1|NOT (quick OR fast)")
	add("F1|quick NOT (fast OR cheap)")
	add("engine")
	add("engine OR motor")
	add("F5|engine")
	add("F5|~engine")
	add("F5|~quick")
	add("F5|quick OR expensive")
	add("F5|search OR ship")
	add("F6|quick")
	add("F6|quick fast")
	add("F6|quick AND fast")
	add("title:running")
	add("title:running OR title:quick")
	add("author:smith")
	add("author:smith running")
	add("title:(running OR quick)")
	add("author:(smith OR jones) title:quick")
	add("title:smith")
	add("F1|title:run*")
	add("F1|title:run* author:smith")
	add("F1|author:smi*")
	add("F1|run*")
	add("F1|run* OR walk")
	add("F1|*ing")
	add("F1|qu?ck")
	add("F1|r*nning")
	add("F1|run* AND quick")
	add("F1|run* NOT quick")
	add("F1|running OR run*")
	add("F1|run* quick")
	add("F1|title:*")
	add("F1|auth*:smith")
	add("F1|run**")
	add("F1|run?")
	add("F2|run*")
	add("F2|~run")
	add("F2|~running")
	add("F2|quick~1")
	add("F2|quick~2")
	add("F2|quick~0.3")
	add("F2|~title:run")
	add("F2|title:~run")
	add("F2|~run*")
	add("F2|~running OR quick")
	add("F2|~runn")
	add("F2|~engin")
	add("F2|~ship")
	add("F2|run~1 OR quick")
	add("running quickly")
	add("\"running quickly\"")
	add("F4|running quickly")
	add("F4|\"running quickly\"")
	add("running NEAR quick")
	add("running NEAR/3 quick")
	add("running NEAR/1 quick")
	add("running ADJ quick")
	add("running ADJ/2 quick")
	add("running ADJ/10 quick")
	add("running NEAR/5 quick cheap")
	add("running NEAR/2 quick cheap")
	add("run ADJ runs")
	add("search NEAR engine")
	add("\"search engine\"")
	add("\"engine search\"")
	add("\"quick fast\"")
	add("\"cheap cheap\"")
	add("cheap cheap")
	add("\"running runs\"")
	add("\"running running\"")
	add("F4|\"search engine\"")
	add("running and quickly")
	add("F10|running and quickly")
	add("F10|running AND quickly")
	add("F10|running or quickly")
	add("F10|running xor quickly")
	add("F10|running AND_NOT quickly")
	add("F10|running AND_MAYBE quickly")
	add("F10|running FILTER quickly")
	add("F10|running and_maybe quickly")
	add("F10|running Near quickly")
	add("F10|running adj quickly")
	add("F10|running and not quickly")
	add("F10|running NOT quickly")
	add("F10|NOT running")
	add("F10|running and (quick OR fast)")
	add("running AND (quick OR fast) AND NOT expensive")
	add("(running OR quick) AND NOT (fast OR cheap)")
	add("running quick fast cheap expensive")
	add("F0|running AND quick")
	add("F0|running OR quick")
	add("F0|+running -quick")
	add("F0|-running +quick")
	add("F0|NOT running")
	add("F0|running NOT quick")
	add("F0|run*")
	add("F0|~running")
	add("F0|\"running quick\"")
	add("F0|running NEAR quick")
	add("F0|(running")
	add("F3|running qui")
	add("F3|running AND")
	add("F3|running \"quick")
	add("F3|title:run")
	add("F3|running OR")
	add("F3|-running")
	add("F3|running +")
	add("F3|run*")
	add("F3|author:smi")
	add("F3|(running OR qui")
	add("F3|running NEAR quic")
	add("nonexistentterm")
	add("nonexistentterm OR running")
	add("nonexistentterm AND running")
	add("F1|NOT nonexistentterm")
	add("F1|nonexistent*")
	add("F1|NOT *")
	add("F1|*")
	add("\"\"")
	add("")
	add("   ")
	add("\" \"")
	add("F1|( OR )")
	add("F1|AND")
	add("F1|-")
	add("F1|()")
	add("F1|\"running")
	add("F1|running)")
	add("F1|running \"")
	add("don't")
	add("AT&T")
	add("U.S.A.")
	add("3.14")
	add("C++")
	add("T-shirt")
	add("co-op")
	add("\"don't\"")
	add("F1|don?t")
	add("F1|at&t")
	add("F1|c++")
	add("F1|t-shirt")
	add("F1|co-op")
	add("hello@example.com")
	add("F1|hello@example*")
	add("F1|example.com")
	add("e.g.")
	add("F7|runnin")
	add("F7|runing quick")
	add("F7|quik")
	add("F7|serch engin")
	add("F7|nonexistentterm")
	add("C|runnin")
	add("C|runing")
	add("C|quik")
	add("C|serch engin")
	add("C|runnin quik")
	add("C|quickly")
	add("C|xyzzyq")
	add("C|runnin OR quik")
	add("C|\"runnin quik\"")
	add("S0,0|running OR quick")
	add("S0,1|running OR quick")
	add("S1,0|running")
	add("S3,0|running OR quick")
	add("S3,1|running OR quick")
	add("S5,0|running")
	add("S5,1|running")
	add("S0,0|")
	add("S1,1|")
	add("S3,0|")
	add("B:hidden")
	add("B:hidden AND running")
	add("B:hidden NOT running")
	add("F1|B:hidden")
	add("F1|B:hidd*")
	add("F1|B:*")
	add("F1|Qid:7")
	add("F1|Qid:1*")
	add("F1|Qid:*")
	add("F8|怡宝")
	add("F8|矿泉水")
	add("F8|怡宝 矿泉水")
	add("F8|\"怡宝 矿泉水\"")
	add("F8|555ml")
	add("F8|怡*")
	add("F8|矿泉水 OR 可乐")
	add("F8|纯牛奶")
	add("F8|title:矿泉水")
	add("F8|怡宝 NEAR 矿泉水")
	add("怡宝")
	add("矿泉水")
	add("F1|怡宝 OR running")
	add("F1|怡*")
	add("E|running")
	add("E|quick OR fast")
	add("E|search engine")
	add("E|title:running")
	add("E|run*")
	add("E|矿泉水")
	add("E|B:hidden")
	add("E|cheap cheap cheap")
	add("W|run")
	add("W|Zrun")
	add("W|XT")
	add("W|XA")
	add("W|B:")
	add("W|Qid:1")
	add("W|怡")
	add("W|zz")
	add("F9|Running")
	add("F9|Running quickly")
	add("Running")
	add("Running quickly")
	add("RUNNING")
	add("F0|Running")
	add("F0|Running quickly")
	add("F9|title:Running")
	add("F0|title:Running")
	add("F0|author:Smith")
	add("F9|author:Smith")
	add("F0|author:smith")
	add("F5|~quick")
	add("F5|~quick OR fast")
	add("F5|title:quick")
	add("F5|searching")
	add("F6|search engine")
	add("F6|searching OR lookup")
	add("F6|title:quick")
	add("F6|\"quick\"")
	add("F5|\"quick\"")
	add("F5|(quick)")
	add("F5|+quick")
	add("F5|-quick fast")
	add("F5|~search")
	add("X|running")
	add("X|running OR quick")
	add("X|run*")
	add("X|~run")
	add("X|\"running quick\"")
	add("X|F5|engine")
	add("X|F0|running NOT quick")
	add("X|F0|+running -quick")
	add("X|F0|NOT running")
	add("X|F1|NEAR/3 running quick")
	add("X|F1|ADJ running quick")
	add("X|F1|title:run*")
	add("X|F1|running ADJ/10 quick")
	add("X|F1|running NEAR quick")
	add("X|F2|~quick")
	add("X|F2|quick~1")
	add("X|F5|engine")
	add("X|F6|quick")
	add("X|F0|-running")
	add("X|F0|+running fast")
	add("X|F0|running -fast")
	add("X|F0|\"running")
	add("X|F3|running qui")
	add("X|F0|(running OR")
	add("X|F0|running AND")
	add("X|F0|\"\"")
	add("X|F0|")
	add("X|F0|NOT running")
	add("X|F1|NOT running")
	add("X|F1|NOT (running OR quick)")
	add("X|F0|quick AND maybe fast")
	add("X|F0|quick FILTER fast")
	add("X|F0|quick XOR fast")
	add("X|F0|author:(smith OR jones) title:quick")
	add("X|F0|title:(running OR quick)")
	add("X|F0|\"quick cheap\" running")
	add("X|F0|running \"quick cheap\"")
	add("X|F0|\"quick\" \"cheap\"")
	add("X|F0|-\"quick cheap\" running")
	add("X|F0|+\"quick cheap\" running")
	add("X|F0|title:\"running quick\"")
	add("X|F0|AT&T")
	add("X|F0|U.S.A.")
	add("X|F0|3.14")
	add("X|F0|C++")
	add("X|F0|don't")
	add("X|F0|T-shirt")
	add("X|F0|hello@example.com")
	add("X|F0|e.g.")
	add("X|F0|x86_64")
	add("X|F0|co-op")
	add("X|F0|nonexistentterm")
	add("X|F0|nonexistentterm OR running")
	add("X|F0|nonexistentterm AND running")
	add("X|F0|nonexistentterm NEAR running")
	add("X|F0|\"nonexistentterm running\"")
	add("X|F0|Qid:7")
	add("X|F0|Qid:7 OR Qid:8")
	add("X|F0|B:hidden")
	add("X|F0|B:hidden AND running")
	add("X|F0|怡宝")
	add("X|F0|怡宝 矿泉水")
	add("X|F8|怡宝 矿泉水")
	add("X|F8|\"怡宝 矿泉水\"")
	add("X|F8|怡*")
	add("X|F8|怡宝 NEAR 矿泉水")
	add("X|F8|title:矿泉水")
	add("X|F8|纯牛奶 OR 可乐")
	add("X|F0|cheap cheap cheap")
	add("X|F0|(running OR (quick AND fast))")
	add("X|F0|((running))")
	add("X|F0|running OR OR quick")
	add("X|F0|running AND OR quick")
	add("X|F0|running AND NOT NOT quick")
	add("X|F0|running AND NOT")
	add("X|F0|running AND_MAYBE")
	add("X|F0|FILTER running")
	add("X|F0|running FILTER")
	add("X|F0|running NEAR")
	add("X|F0|NEAR running quick")
	add("X|F0|ADJ/2 running quick")
	add("X|F0|running ADJ/0 quick")
	add("X|F0|running ADJ/1 quick")
	add("X|F0|running NEAR/0 quick")
	add("X|F0|running NEAR/1 quick")
	add("X|F0|running NEAR/2 quick")
	add("X|F0|running NEAR/3 quick cheap")
	add("X|F0|running NEAR/2 quick cheap")
	add("X|F0|running ADJ/3 quick ADJ/4 cheap")
	add("X|F0|running NEAR/3 quick NEAR/4 cheap")
	add("X|F0|(running NEAR quick) OR (cheap ADJ fast)")
	add("X|F0|\"a b c\" \"d e\"")
	add("X|F0|title:author:smith")
	add("X|F0|title:")
	add("X|F0|:running")
	add("X|F0|:")
	add("X|F0|a:b:c")
	add("X|F0|unknown:running")
	add("X|F0|unknown:running OR quick")
	add("X|F0|\"unknown:running\"")
	add("X|F0|-title:running")
	add("X|F0|+title:running")
	add("X|F0|-author:(smith OR jones)")
	add("X|F0|(title:running)")
	add("X|F0|(title:running title:quick)")
	add("X|F0|\"title:running title:quick\"")
	add("X|F0|title:(running quick)")
	add("X|F0|title:(\"running quick\")")
	add("X|F0|title:running quick")
	add("X|F0|quick title:running")
	add("X|F0|author:smith title:running running")
	add("X|F0|smith-jones")
	add("X|F0|running-quick")
	add("X|F0|running_quick")
	add("X|F0|running.quick")
	add("X|F0|running/quick")
	add("X|F0|running\\quick")
	add("X|F0|running@quick")
	add("X|F0|running+quick")
	add("X|F0|running&quick")
	add("X|F0|running'quick")
	add("X|F0|running,quick")
	add("X|F0|running;quick")
	add("X|F0|running!quick")
	add("X|F0|running?quick")
	add("X|F0|running*quick")
	add("X|F0|~running")
	add("X|F0|running~")
	add("X|F0|running~2")
	add("X|F0|running~x")
	add("X|F0|~2")
	add("X|F0|~")
	add("X|F0|'running'")
	add("X|F0|running's")
	add("X|F0|Running'S")
	add("X|F0|\"running's quick\"")
	add("X|F0|running's quick")
	add("X|F0|U.S.A running")
	add("X|F0|running U.S.A")
	add("X|F0|3.14 running")
	add("X|F0|running 3.14.15")
	add("X|F0|running x86_64")
	add("X|F0|x86_64 running")
	add("X|F0|running123")
	add("X|F0|123running")
	add("X|F0|123")
	add("X|F0|running 123 quick")
	add("X|F0|running 123quick")
	add("X|F0|1running")
	add("X|F0|1.2.3")
	add("X|F0|..running")
	add("X|F0|running..")
	add("X|F0|running..quick")
	add("X|F0|running...quick")
	add("X|F0|.")
	add("X|F0|..")
	add("X|F0|...")
	add("X|F0|a.b.c")
	add("X|F0|a..b")
	add("X|F0|a...b")
	add("X|F0|-running")
	add("X|F0|- running")
	add("X|F0|-  running")
	add("X|F0|+running")
	add("X|F0|+ running")
	add("X|F0|running - quick")
	add("X|F0|running -quick")
	add("X|F0|running- quick")
	add("X|F0|running + quick")
	add("X|F0|running +quick")
	add("X|F0|running-quick-fast")
	add("X|F0|-running-quick")
	add("X|F0|--running")
	add("X|F0|++running")
	add("X|F0|+-running")
	add("X|F0|-+running")
	add("X|F0|running -- quick")
	add("X|F0|running - - quick")
	add("X|F0|running ++ quick")
	add("X|F0|NOT NOT running")
	add("X|F0|NOT NOT NOT running")
	add("X|F1|NOT NOT running")
	add("X|F0|NOT")
	add("X|F0|NOT running NOT quick")
	add("X|F0|running NOT NOT quick")
	add("X|F0|running AND NOT quick AND NOT cheap")
	add("X|F0|running AND NOT (quick OR cheap)")
	add("X|F0|running AND NOT (quick AND cheap)")
	add("X|F0|NOT (running AND quick)")
	add("X|F0|running OR NOT quick")
	add("X|F1|running OR NOT quick")
	add("X|F1|NOT running OR quick")
	add("X|F1|-running OR quick")
	add("X|F1|quick OR -running")
	add("X|F1|-running AND quick")
	add("X|F1|(NOT running) AND quick")
	add("X|F1|- (running OR quick)")
	add("X|F1|- (running)")
	add("X|F0|running NOT (NOT quick)")
	add("X|F1|running NOT (NOT quick)")
	add("X|F0|running XOR quick XOR cheap")
	add("X|F0|(running XOR quick) XOR cheap")
	add("X|F0|running AND quick XOR cheap")
	add("X|F0|running XOR quick AND cheap")
	add("X|F0|running OR quick XOR cheap")
	add("X|F0|running XOR quick OR cheap")
	add("X|F0|running AND quick OR cheap")
	add("X|F0|running OR quick AND cheap")
	add("X|F0|running AND quick AND_MAYBE cheap")
	add("X|F0|running AND_MAYBE quick AND cheap")
	add("X|F0|running AND_MAYBE quick AND_MAYBE cheap")
	add("X|F0|running FILTER quick FILTER cheap")
	add("X|F0|running FILTER (quick FILTER cheap)")
	add("X|F0|(running FILTER quick) FILTER cheap")
	add("X|F0|running FILTER quick AND cheap")
	add("X|F0|running AND quick FILTER cheap")
	add("X|F0|running FILTER (quick AND cheap)")
	add("X|F0|(running AND quick) FILTER cheap")
	add("X|F0|running AND_MAYBE (quick AND cheap)")
	add("X|F0|(running AND_MAYBE quick) AND cheap")
	add("X|F0|running AND (quick AND_MAYBE cheap)")
	add("X|F0|running AND_MAYBE quick OR cheap")
	add("X|F0|running OR quick AND_MAYBE cheap")
	add("X|F0|running AND_NOT quick OR cheap")
	add("X|F0|running OR quick AND_NOT cheap")
	add("X|F0|running AND_NOT (quick OR cheap)")
	add("X|F0|(running OR quick) AND_NOT cheap")
	add("X|F0|running AND_NOT quick AND_NOT cheap")
	add("X|F0|running AND quick AND_NOT (cheap OR expensive)")
	add("X|F0|running OR NOT (quick OR cheap)")
	add("X|F0|running NEAR quick OR cheap")
	add("X|F0|running OR quick NEAR cheap")
	add("X|F0|(running NEAR quick) NEAR cheap")
	add("X|F0|running NEAR (quick NEAR cheap)")
	add("X|F0|running NEAR quick NEAR cheap")
	add("X|F0|running ADJ quick NEAR cheap")
	add("X|F0|running NEAR quick ADJ cheap")
	add("X|F0|\"running quick\" OR \"cheap fast\"")
	add("X|F0|\"running quick\" AND \"cheap fast\"")
	add("X|F0|\"running quick\" cheap")
	add("X|F0|running \"quick cheap\"")
	add("X|F0|\"running\" \"quick\" \"cheap\"")
	add("X|F0|\"running quick cheap\"")
	add("X|F0|\"running quick\" OR quick")
	add("X|F0|\"running quick\" NOT quick")
	add("X|F0|\"running quick\" NEAR cheap")
	add("X|F0|\"running\" NEAR \"quick\"")
	add("X|F0|running NEAR \"quick cheap\"")
	add("X|F0|\"running cheap\" NEAR \"quick fast\"")
	add("X|F0|title:\"running quick\" cheap")
	add("X|F0|title:running \"quick cheap\"")
	add("X|F0|\"title:running title:quick\" cheap")
	add("X|F0|\"running quick\" title:cheap")
	add("X|F0|+\"running quick\"")
	add("X|F0|-\"running quick\"")
	add("X|F0|-\"running quick\" running")
	add("X|F0|+\"running quick\" -\"cheap fast\"")
	add("X|F0|\"running\" -\"quick\"")
	add("X|F0|(\"running quick\")")
	add("X|F0|(\"running quick\" OR \"cheap fast\")")
	add("X|F0|\"running quick\" AND (\"cheap fast\" OR \"slow cheap\")")
	add("X|F0|\"running")
	add("X|F0|running\"")
	add("X|F0|\"running quick")
	add("X|F0|running quick\"")
	add("X|F0|\"\" running")
	add("X|F0|running \"\"")
	add("X|F0|\"\" \"\"")
	add("X|F0|\"\" \"quick\"")
	add("X|F0|\" \"")
	add("X|F0|\"  running  \"")
	add("X|F0|\"running  quick\"")
	add("X|F0|\"running\tquick\"")
	add("X|F0|\"running\nquick\"")
	add("X|F0|\"running, quick\"")
	add("X|F0|\"running,quick\"")
	add("X|F0|\"running. quick\"")
	add("X|F0|\"running.quick\"")
	add("X|F0|\"running-quick\"")
	add("X|F0|\"running_quick\"")
	add("X|F0|\"running/quick\"")
	add("X|F0|\"running\\quick\"")
	add("X|F0|\"running@quick\"")
	add("X|F0|\"AT&T\"")
	add("X|F0|\"U.S.A.\"")
	add("X|F0|\"3.14\"")
	add("X|F0|\"C++\"")
	add("X|F0|\"don't\"")
	add("X|F0|\"T-shirt\"")
	add("X|F0|\"co-op\"")
	add("X|F0|\"hello@example.com\"")
	add("X|F0|\"e.g.\"")
	add("X|F0|\"x86_64\"")
	add("X|F0|\"running\" \"\" \"quick\"")
	add("X|F0|\"running \"\" quick\"")
	add("X|F0|\"running\"\" quick\"")
	add("X|F0|\"running\"\"")
	add("X|F0|\"\"\"")
	add("X|F0|\"\"\"\"")
	add("X|F0|\"running quick\"\"")
	add("X|F0|\"running quick\" cheap\" fast\"")
	add("X|F0|running \"cheap fast\" \"slow cheap\" quick")
	add("X|F0|title:\"\"")
	add("X|F0|author:\"\"")
	add("X|F0|title:\"running\"")
	add("X|F0|title:\"running quick\"")
	add("X|F0|\"title:running quick\"")
	add("X|F0|\"title:running\" title:quick")
	add("X|F0|title:(\"running quick\")")
	add("X|F0|title:(\"running\" \"quick\")")
	add("X|F0|title:(running \"quick cheap\")")
	add("X|F0|\"running\" title:\"quick cheap\"")
	add("X|F0|\"running quick\" author:smith")
	add("X|F0|author:smith \"running quick\"")
	add("X|F0|\"author:smith running\" quick")
	add("X|F0|(author:smith \"running quick\")")
	add("X|F0|author:(smith \"running quick\")")
	add("X|F0|author:(\"smith running\")")
	add("X|F0|title:(\"running\" OR \"quick\")")
	add("X|F0|(title:running OR title:quick) \"cheap fast\"")
	add("X|F0|\"cheap fast\" (title:running OR title:quick)")
	add("X|F0|(running AND quick) OR (\"cheap fast\" AND \"slow cheap\")")
	add("X|F0|((running AND quick) OR \"cheap fast\") AND NOT \"slow cheap\"")
	add("X|F0|\"running\" NEAR title:quick")
	add("X|F0|title:running NEAR \"quick\"")
	add("X|F0|\"running quick\" NEAR title:cheap")
	add("X|F0|title:running NEAR \"quick cheap\"")
	add("X|F0|running NEAR (quick OR cheap)")
	add("X|F0|(running OR quick) NEAR cheap")
	add("X|F0|(running OR quick) NEAR (cheap OR fast)")
	add("X|F0|running AND NOT (quick NEAR cheap)")
	add("X|F0|(running NEAR quick) AND NOT cheap")
	add("X|F0|running FILTER (quick NEAR cheap)")
	add("X|F0|(running NEAR quick) FILTER cheap")
	add("X|F0|running AND_MAYBE (quick NEAR cheap)")
	add("X|F0|(running NEAR quick) AND_MAYBE cheap")
	add("X|F0|running XOR (quick NEAR cheap)")
	add("X|F0|(running NEAR quick) XOR cheap")
	add("X|F0|(running NEAR quick) XOR (cheap ADJ fast)")
	add("X|F0|NEAR/(running quick) cheap")
	add("X|F0|running NEAR (NEAR quick cheap)")
	add("X|F0|(running NEAR quick) NEAR (cheap ADJ fast)")
	add("X|F0|running NEAR quick NEAR/2 cheap NEAR/3 fast")
	add("X|F0|running ADJ quick ADJ/2 cheap ADJ/3 fast")
	add("X|F0|running NEAR quick ADJ/2 cheap NEAR/3 fast")
	add("X|F0|running ADJ quick NEAR/2 cheap ADJ/3 fast")
	add("X|F0|running NEAR/10 quick ADJ/10 cheap NEAR/10 fast")
	add("X|F0|running ADJ/10 quick NEAR/10 cheap ADJ/10 fast")
	add("X|F0|\"running quick cheap fast\"")
	add("X|F0|\"running quick cheap fast slow\"")
	add("X|F0|\"running quick\" \"cheap fast\" \"slow cheap\"")
	add("X|F0|\"running quick\" \"cheap fast\" \"slow\"")
	add("X|F0|\"running\" \"quick\" \"cheap\" \"fast\" \"slow\"")
	add("X|F0|\"running quick cheap\" \"fast slow\"")
	add("X|F0|(\"running quick\" OR \"cheap fast\" OR \"slow cheap\")")
	add("X|F0|(\"running quick\" AND \"cheap fast\" AND \"slow cheap\")")
	add("X|F0|(\"running quick\" NEAR \"cheap fast\" NEAR \"slow cheap\")")
	add("X|F0|(\"running quick\" ADJ \"cheap fast\" ADJ \"slow cheap\")")
	add("X|F0|(\"running quick\" NEAR/2 \"cheap fast\" NEAR/3 \"slow cheap\")")
	add("X|F0|(\"running quick\" XOR \"cheap fast\" XOR \"slow cheap\")")
	add("X|F0|(\"running quick\" AND_MAYBE \"cheap fast\" AND_MAYBE \"slow cheap\")")
	add("X|F0|(\"running quick\" FILTER \"cheap fast\" FILTER \"slow cheap\")")
	add("X|F0|(\"running quick\" AND_NOT \"cheap fast\" AND_NOT \"slow cheap\")")
	add("X|F0|(\"running quick\" NOT \"cheap fast\" NOT \"slow cheap\")")
	add("X|F0|(\"running quick\" OR \"cheap fast\") AND (\"slow cheap\" OR \"fast cheap\")")
	add("X|F0|(\"running quick\" AND \"cheap fast\") OR (\"slow cheap\" AND \"fast cheap\")")
	add("X|F0|(\"running quick\" NEAR \"cheap fast\") OR (\"slow cheap\" NEAR \"fast cheap\")")
	add("X|F0|(\"running quick\" ADJ \"cheap fast\") AND (\"slow cheap\" ADJ \"fast cheap\")")
	add("X|F0|(\"running quick\" AND \"cheap fast\") NEAR (\"slow cheap\" AND \"fast cheap\")")
	add("X|F0|(\"running quick\" OR \"cheap fast\") ADJ (\"slow cheap\" OR \"fast cheap\")")
	add("X|F0|title:(\"running quick\" OR \"cheap fast\")")
	add("X|F0|author:(\"smith running\" AND \"jones quick\")")
	add("X|F0|title:(\"running quick\" NEAR \"cheap fast\")")
	add("X|F0|title:(\"running quick\" ADJ \"cheap fast\")")
	add("X|F0|title:(\"running quick\" AND \"cheap fast\")")
	add("X|F0|title:(\"running quick\" XOR \"cheap fast\")")
	add("X|F0|title:(\"running quick\" AND_MAYBE \"cheap fast\")")
	add("X|F0|title:(\"running quick\" FILTER \"cheap fast\")")
	add("X|F0|title:(\"running quick\" AND_NOT \"cheap fast\")")
	add("X|F0|title:(\"running quick\" NOT \"cheap fast\")")
	add("X|F0|author:(\"smith\" OR \"jones\" OR \"brown\")")
	add("X|F0|author:(\"smith\" AND \"jones\" AND \"brown\")")
	add("X|F0|author:(\"smith\" NEAR \"jones\" NEAR \"brown\")")
	add("X|F0|author:(\"smith\" ADJ \"jones\" ADJ \"brown\")")
	add("X|F0|author:(\"smith\" XOR \"jones\" XOR \"brown\")")
	add("X|F0|author:(\"smith\" AND_MAYBE \"jones\" AND_MAYBE \"brown\")")
	add("X|F0|author:(\"smith\" FILTER \"jones\" FILTER \"brown\")")
	add("X|F0|author:(\"smith\" AND_NOT \"jones\" AND_NOT \"brown\")")
	add("X|F0|author:(\"smith\" NOT \"jones\" NOT \"brown\")")
	add("X|F0|title:(\"running\" OR \"quick\") AND author:(\"smith\" OR \"jones\")")
	add("X|F0|title:(\"running\" AND \"quick\") OR author:(\"smith\" AND \"jones\")")
	add("X|F0|title:(\"running\" NEAR \"quick\") AND author:(\"smith\" NEAR \"jones\")")
	add("X|F0|title:(\"running\" ADJ \"quick\") OR author:(\"smith\" ADJ \"jones\")")
	add("X|F0|title:(\"running\" XOR \"quick\") AND author:(\"smith\" XOR \"jones\")")
	add("X|F0|title:(\"running\" AND_MAYBE \"quick\") OR author:(\"smith\" AND_MAYBE \"jones\")")
	add("X|F0|title:(\"running\" FILTER \"quick\") AND author:(\"smith\" FILTER \"jones\")")
	add("X|F0|title:(\"running\" AND_NOT \"quick\") OR author:(\"smith\" AND_NOT \"jones\")")
	add("X|F0|title:(\"running\" NOT \"quick\") AND author:(\"smith\" NOT \"jones\")")
	add("X|F0|(title:running OR title:quick) AND (author:smith OR author:jones)")
	add("X|F0|(title:running AND title:quick) OR (author:smith AND author:jones)")
	add("X|F0|(title:running NEAR title:quick) AND (author:smith NEAR author:jones)")
	add("X|F0|(title:running ADJ title:quick) OR (author:smith ADJ author:jones)")
	add("X|F0|(title:running XOR title:quick) AND (author:smith XOR author:jones)")
	add("X|F0|(title:running AND_MAYBE title:quick) OR (author:smith AND_MAYBE author:jones)")
	add("X|F0|(title:running FILTER title:quick) AND (author:smith FILTER author:jones)")
	add("X|F0|(title:running AND_NOT title:quick) OR (author:smith AND_NOT author:jones)")
	add("X|F0|(title:running NOT title:quick) AND (author:smith NOT author:jones)")
	add("X|F0|title:(running OR quick) author:(smith OR jones)")
	add("X|F0|title:(running AND quick) author:(smith AND jones)")
	add("X|F0|title:(running NEAR quick) author:(smith NEAR jones)")
	add("X|F0|title:(running ADJ quick) author:(smith ADJ jones)")
	add("X|F0|title:(running XOR quick) author:(smith XOR jones)")
	add("X|F0|title:(running AND_MAYBE quick) author:(smith AND_MAYBE jones)")
	add("X|F0|title:(running FILTER quick) author:(smith FILTER jones)")
	add("X|F0|title:(running AND_NOT quick) author:(smith AND_NOT jones)")
	add("X|F0|title:(running NOT quick) author:(smith NOT jones)")
	add("X|F0|Qid:1 OR Qid:2 OR Qid:3 OR Qid:4 OR Qid:5")
	add("X|F0|Qid:1 AND Qid:2 AND Qid:3 AND Qid:4 AND Qid:5")
	add("X|F0|Qid:1 NEAR Qid:2 NEAR Qid:3 NEAR Qid:4 NEAR Qid:5")
	add("X|F0|Qid:1 ADJ Qid:2 ADJ Qid:3 ADJ Qid:4 ADJ Qid:5")
	add("X|F0|Qid:1 XOR Qid:2 XOR Qid:3 XOR Qid:4 XOR Qid:5")
	add("X|F0|Qid:1 AND_MAYBE Qid:2 AND_MAYBE Qid:3 AND_MAYBE Qid:4 AND_MAYBE Qid:5")
	add("X|F0|Qid:1 FILTER Qid:2 FILTER Qid:3 FILTER Qid:4 FILTER Qid:5")
	add("X|F0|Qid:1 AND_NOT Qid:2 AND_NOT Qid:3 AND_NOT Qid:4 AND_NOT Qid:5")
	add("X|F0|Qid:1 NOT Qid:2 NOT Qid:3 NOT Qid:4 NOT Qid:5")
	add("X|F0|B:hidden OR Qid:1")
	add("X|F0|B:hidden AND Qid:1")
	add("X|F0|B:hidden NEAR Qid:1")
	add("X|F0|B:hidden ADJ Qid:1")
	add("X|F0|B:hidden XOR Qid:1")
	add("X|F0|B:hidden AND_MAYBE Qid:1")
	add("X|F0|B:hidden FILTER Qid:1")
	add("X|F0|B:hidden AND_NOT Qid:1")
	add("X|F0|B:hidden NOT Qid:1")
	add("X|F0|(B:hidden OR Qid:1) AND (B:hidden OR Qid:2)")
	add("X|F0|(B:hidden AND Qid:1) OR (B:hidden AND Qid:2)")
	add("X|F0|(B:hidden NEAR Qid:1) AND (B:hidden NEAR Qid:2)")
	add("X|F0|(B:hidden ADJ Qid:1) OR (B:hidden ADJ Qid:2)")
	add("X|F0|(B:hidden XOR Qid:1) AND (B:hidden XOR Qid:2)")
	add("X|F0|(B:hidden AND_MAYBE Qid:1) OR (B:hidden AND_MAYBE Qid:2)")
	add("X|F0|(B:hidden FILTER Qid:1) AND (B:hidden FILTER Qid:2)")
	add("X|F0|(B:hidden AND_NOT Qid:1) OR (B:hidden AND_NOT Qid:2)")
	add("X|F0|(B:hidden NOT Qid:1) AND (B:hidden NOT Qid:2)")
	add("X|F0|title:(\"running quick\" OR author:(smith OR jones))")
	add("X|F0|title:(\"running quick\" AND author:(smith AND jones))")
	add("X|F0|title:(\"running quick\" NEAR author:(smith NEAR jones))")
	add("X|F0|title:(\"running quick\" ADJ author:(smith ADJ jones))")
	add("X|F0|title:(\"running quick\" XOR author:(smith XOR jones))")
	add("X|F0|title:(\"running quick\" AND_MAYBE author:(smith AND_MAYBE jones))")
	add("X|F0|title:(\"running quick\" FILTER author:(smith FILTER jones))")
	add("X|F0|title:(\"running quick\" AND_NOT author:(smith AND_NOT jones))")
	add("X|F0|title:(\"running quick\" NOT author:(smith NOT jones))")
	add("X|F0|author:(title:(\"running quick\") OR (smith OR jones))")
	add("X|F0|author:(title:(\"running quick\") AND (smith AND jones))")
	add("X|F0|author:(title:(\"running quick\") NEAR (smith NEAR jones))")
	add("X|F0|author:(title:(\"running quick\") ADJ (smith ADJ jones))")
	add("X|F0|author:(title:(\"running quick\") XOR (smith XOR jones))")
	add("X|F0|author:(title:(\"running quick\") AND_MAYBE (smith AND_MAYBE jones))")
	add("X|F0|author:(title:(\"running quick\") FILTER (smith FILTER jones))")
	add("X|F0|author:(title:(\"running quick\") AND_NOT (smith AND_NOT jones))")
	add("X|F0|author:(title:(\"running quick\") NOT (smith NOT jones))")
	add("X|F0|(title:running) (title:quick)")
	add("X|F0|\"(title:running)\" \"(title:quick)\"")
	add("X|F0|(\"title:running\") (\"title:quick\")")
	add("X|F0|\"(title:running title:quick)\"")
	add("X|F0|title:(\"(running quick)\")")
	add("X|F0|author:(\"(smith jones)\")")
	add("X|F0|(title:running title:quick) (author:smith author:jones)")
	add("X|F0|\"title:running title:quick\" \"author:smith author:jones\"")
	add("X|F0|title:(\"running quick\") author:(\"smith jones\")")
	add("X|F0|(title:(\"running quick\")) (author:(\"smith jones\"))")
	add("X|F0|((title:(\"running quick\"))) ((author:(\"smith jones\")))")
	add("X|F0|(((title:(\"running quick\")))) (((author:(\"smith jones\"))))")
	add("X|F0|((((title:(\"running quick\"))))) ((((author:(\"smith jones\")))))")
	add("X|F0|(((((title:(\"running quick\")))))) (((((author:(\"smith jones\"))))))")
	add("X|F0|((((((title:(\"running quick\"))))))) ((((((author:(\"smith jones\")))))))")
	add("X|F0|(((((((title:(\"running quick\")))))))) (((((((author:(\"smith jones\"))))))))")
	add("X|F0|((((((((title:(\"running quick\"))))))))) ((((((((author:(\"smith jones\")))))))))")
	add("X|F0|(((((((((title:(\"running quick\")))))))))) (((((((((author:(\"smith jones\"))))))))))")
	add("X|F0|((((((((((title:(\"running quick\"))))))))))) ((((((((((author:(\"smith jones\")))))))))))")
	add("X|F0|(\"running quick cheap fast slow expensive\")")
	add("X|F0|\"running quick cheap fast slow expensive\"")
	add("X|F0|\"running quick cheap fast slow expensive cheap\"")
	add("X|F0|\"running running running running running\"")
	add("X|F0|\"running running\"")
	add("X|F0|\"running running running\"")
	add("X|F0|\"running quick running\"")
	add("X|F0|\"running quick running quick\"")
	add("X|F0|\"running running quick quick\"")
	add("X|F0|\"quick quick running running\"")
	add("X|F0|running running running running running")
	add("X|F0|running running")
	add("X|F0|running running running")
	add("X|F0|running quick running")
	add("X|F0|running quick running quick")
	add("X|F0|running running quick quick")
	add("X|F0|quick quick running running")
	add("X|F0|running running running running running running")
	add("X|F0|running OR running OR running")
	add("X|F0|running AND running AND running")
	add("X|F0|running NEAR running NEAR running")
	add("X|F0|running ADJ running ADJ running")
	add("X|F0|running XOR running XOR running")
	add("X|F0|running AND_MAYBE running AND_MAYBE running")
	add("X|F0|running FILTER running FILTER running")
	add("X|F0|running AND_NOT running AND_NOT running")
	add("X|F0|running NOT running NOT running")
	add("X|F0|running AND (running OR running)")
	add("X|F0|(running OR running) AND running")
	add("X|F0|running NEAR (running OR quick)")
	add("X|F0|(running OR quick) NEAR running")
	add("X|F0|running AND NOT (running OR quick)")
	add("X|F0|(running OR quick) AND NOT running")
	add("X|F0|running FILTER (running OR quick)")
	add("X|F0|(running OR quick) FILTER running")
	add("X|F0|running AND_MAYBE (running OR quick)")
	add("X|F0|(running OR quick) AND_MAYBE running")
	add("X|F0|running XOR (running OR quick)")
	add("X|F0|(running OR quick) XOR running")
	add("X|F0|\"running\" NEAR running")
	add("X|F0|running NEAR \"running\"")
	add("X|F0|\"running\" ADJ running")
	add("X|F0|running ADJ \"running\"")
	add("X|F0|\"running\" AND running")
	add("X|F0|running AND \"running\"")
	add("X|F0|\"running\" OR running")
	add("X|F0|running OR \"running\"")
	add("X|F0|\"running\" XOR running")
	add("X|F0|running XOR \"running\"")
	add("X|F0|\"running\" AND_MAYBE running")
	add("X|F0|running AND_MAYBE \"running\"")
	add("X|F0|\"running\" FILTER running")
	add("X|F0|running FILTER \"running\"")
	add("X|F0|\"running\" AND_NOT running")
	add("X|F0|running AND_NOT \"running\"")
	add("X|F0|\"running\" NOT running")
	add("X|F0|running NOT \"running\"")
	add("X|F0|\"running quick\" AND \"quick running\"")
	add("X|F0|\"running quick\" OR \"quick running\"")
	add("X|F0|\"running quick\" NEAR \"quick running\"")
	add("X|F0|\"running quick\" ADJ \"quick running\"")
	add("X|F0|\"running quick\" XOR \"quick running\"")
	add("X|F0|\"running quick\" AND_MAYBE \"quick running\"")
	add("X|F0|\"running quick\" FILTER \"quick running\"")
	add("X|F0|\"running quick\" AND_NOT \"quick running\"")
	add("X|F0|\"running quick\" NOT \"quick running\"")
	add("X|F0|(running AND quick) AND (cheap AND fast)")
	add("X|F0|(running AND quick) OR (cheap AND fast)")
	add("X|F0|(running AND quick) NEAR (cheap AND fast)")
	add("X|F0|(running AND quick) ADJ (cheap AND fast)")
	add("X|F0|(running AND quick) XOR (cheap AND fast)")
	add("X|F0|(running AND quick) AND_MAYBE (cheap AND fast)")
	add("X|F0|(running AND quick) FILTER (cheap AND fast)")
	add("X|F0|(running AND quick) AND_NOT (cheap AND fast)")
	add("X|F0|(running AND quick) NOT (cheap AND fast)")
	add("X|F0|(running OR quick) AND (cheap OR fast)")
	add("X|F0|(running OR quick) OR (cheap OR fast)")
	add("X|F0|(running OR quick) NEAR (cheap OR fast)")
	add("X|F0|(running OR quick) ADJ (cheap OR fast)")
	add("X|F0|(running OR quick) XOR (cheap OR fast)")
	add("X|F0|(running OR quick) AND_MAYBE (cheap OR fast)")
	add("X|F0|(running OR quick) FILTER (cheap OR fast)")
	add("X|F0|(running OR quick) AND_NOT (cheap OR fast)")
	add("X|F0|(running OR quick) NOT (cheap OR fast)")
	add("X|F0|(running NEAR quick) AND (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) OR (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) NEAR (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) ADJ (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) XOR (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) AND_MAYBE (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) FILTER (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) AND_NOT (cheap NEAR fast)")
	add("X|F0|(running NEAR quick) NOT (cheap NEAR fast)")
	add("X|F0|(running ADJ quick) AND (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) OR (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) NEAR (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) ADJ (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) XOR (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) AND_MAYBE (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) FILTER (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) AND_NOT (cheap ADJ fast)")
	add("X|F0|(running ADJ quick) NOT (cheap ADJ fast)")
	add("X|F0|(running XOR quick) AND (cheap XOR fast)")
	add("X|F0|(running XOR quick) OR (cheap XOR fast)")
	add("X|F0|(running XOR quick) NEAR (cheap XOR fast)")
	add("X|F0|(running XOR quick) ADJ (cheap XOR fast)")
	add("X|F0|(running XOR quick) XOR (cheap XOR fast)")
	add("X|F0|(running XOR quick) AND_MAYBE (cheap XOR fast)")
	add("X|F0|(running XOR quick) FILTER (cheap XOR fast)")
	add("X|F0|(running XOR quick) AND_NOT (cheap XOR fast)")
	add("X|F0|(running XOR quick) NOT (cheap XOR fast)")
	add("X|F0|(running AND_MAYBE quick) AND (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) OR (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) NEAR (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) ADJ (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) XOR (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) AND_MAYBE (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) FILTER (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) AND_NOT (cheap AND_MAYBE fast)")
	add("X|F0|(running AND_MAYBE quick) NOT (cheap AND_MAYBE fast)")
	add("X|F0|(running FILTER quick) AND (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) OR (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) NEAR (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) ADJ (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) XOR (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) AND_MAYBE (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) FILTER (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) AND_NOT (cheap FILTER fast)")
	add("X|F0|(running FILTER quick) NOT (cheap FILTER fast)")
	add("X|F0|(running AND_NOT quick) AND (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) OR (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) NEAR (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) ADJ (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) XOR (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) AND_MAYBE (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) FILTER (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) AND_NOT (cheap AND_NOT fast)")
	add("X|F0|(running AND_NOT quick) NOT (cheap AND_NOT fast)")
	add("X|F0|(running NOT quick) AND (cheap NOT fast)")
	add("X|F0|(running NOT quick) OR (cheap NOT fast)")
	add("X|F0|(running NOT quick) NEAR (cheap NOT fast)")
	add("X|F0|(running NOT quick) ADJ (cheap NOT fast)")
	add("X|F0|(running NOT quick) XOR (cheap NOT fast)")
	add("X|F0|(running NOT quick) AND_MAYBE (cheap NOT fast)")
	add("X|F0|(running NOT quick) FILTER (cheap NOT fast)")
	add("X|F0|(running NOT quick) AND_NOT (cheap NOT fast)")
	add("X|F0|(running NOT quick) NOT (cheap NOT fast)")
	add("X|F0|(running AND (quick OR (cheap AND (fast OR (slow AND (expensive OR running))))))")
	add("X|F0|running AND (quick OR (cheap AND (fast OR (slow AND (expensive OR running)))))")
	add("X|F0|((((((running))))))")
	add("X|F0|(((((((running)))))))")
	add("X|F0|((((((((running))))))))")
	add("X|F0|(((((((((running)))))))))")
	add("X|F0|((((((((((running))))))))))")
	add("X|F0|\"((((((running))))))\"")
	add("X|F0|\"(((((((running)))))))\"")
	add("X|F0|\"((((((((running))))))))\"")
	add("X|F0|\"(((((((((running)))))))))\"")
	add("X|F0|\"((((((((((running))))))))))\"")
	add("X|F0|(((((((running OR quick)))))))")
	add("X|F0|\"(((((((running OR quick)))))))\"")
	add("X|F0|(((((((running AND quick)))))))")
	add("X|F0|\"(((((((running AND quick)))))))\"")
	add("X|F0|(((((((running NEAR quick)))))))")
	add("X|F0|\"(((((((running NEAR quick)))))))\"")
	add("X|F0|(((((((running ADJ quick)))))))")
	add("X|F0|\"(((((((running ADJ quick)))))))\"")
	add("X|F0|(((((((running XOR quick)))))))")
	add("X|F0|\"(((((((running XOR quick)))))))\"")
	add("X|F0|(((((((running AND_MAYBE quick)))))))")
	add("X|F0|\"(((((((running AND_MAYBE quick)))))))\"")
	add("X|F0|(((((((running FILTER quick)))))))")
	add("X|F0|\"(((((((running FILTER quick)))))))\"")
	add("X|F0|(((((((running AND_NOT quick)))))))")
	add("X|F0|\"(((((((running AND_NOT quick)))))))\"")
	add("X|F0|(((((((running NOT quick)))))))")
	add("X|F0|\"(((((((running NOT quick)))))))\"")
	add("X|F0|title:(((((((running)))))))")
	add("X|F0|author:(((((((smith)))))))")
	add("X|F0|title:(((((((running OR quick)))))))")
	add("X|F0|author:(((((((smith OR jones)))))))")
	add("X|F0|title:(((((((running AND quick)))))))")
	add("X|F0|author:(((((((smith AND jones)))))))")
	add("X|F0|title:(((((((running NEAR quick)))))))")
	add("X|F0|author:(((((((smith NEAR jones)))))))")
	add("X|F0|title:(((((((running ADJ quick)))))))")
	add("X|F0|author:(((((((smith ADJ jones)))))))")
	add("X|F0|title:(((((((running XOR quick)))))))")
	add("X|F0|author:(((((((smith XOR jones)))))))")
	add("X|F0|title:(((((((running AND_MAYBE quick)))))))")
	add("X|F0|author:(((((((smith AND_MAYBE jones)))))))")
	add("X|F0|title:(((((((running FILTER quick)))))))")
	add("X|F0|author:(((((((smith FILTER jones)))))))")
	add("X|F0|title:(((((((running AND_NOT quick)))))))")
	add("X|F0|author:(((((((smith AND_NOT jones)))))))")
	add("X|F0|title:(((((((running NOT quick)))))))")
	add("X|F0|author:(((((((smith NOT jones)))))))")
	add("X|F0|(title:running) AND (author:smith)")
	add("X|F0|(title:running) OR (author:smith)")
	add("X|F0|(title:running) NEAR (author:smith)")
	add("X|F0|(title:running) ADJ (author:smith)")
	add("X|F0|(title:running) XOR (author:smith)")
	add("X|F0|(title:running) AND_MAYBE (author:smith)")
	add("X|F0|(title:running) FILTER (author:smith)")
	add("X|F0|(title:running) AND_NOT (author:smith)")
	add("X|F0|(title:running) NOT (author:smith)")
	add("X|F0|(title:(running)) AND (author:(smith))")
	add("X|F0|(title:(running)) OR (author:(smith))")
	add("X|F0|(title:(running)) NEAR (author:(smith))")
	add("X|F0|(title:(running)) ADJ (author:(smith))")
	add("X|F0|(title:(running)) XOR (author:(smith))")
	add("X|F0|(title:(running)) AND_MAYBE (author:(smith))")
	add("X|F0|(title:(running)) FILTER (author:(smith))")
	add("X|F0|(title:(running)) AND_NOT (author:(smith))")
	add("X|F0|(title:(running)) NOT (author:(smith))")
	add("X|F0|((title:running)) AND ((author:smith))")
	add("X|F0|((title:running)) OR ((author:smith))")
	add("X|F0|((title:running)) NEAR ((author:smith))")
	add("X|F0|((title:running)) ADJ ((author:smith))")
	add("X|F0|((title:running)) XOR ((author:smith))")
	add("X|F0|((title:running)) AND_MAYBE ((author:smith))")
	add("X|F0|((title:running)) FILTER ((author:smith))")
	add("X|F0|((title:running)) AND_NOT ((author:smith))")
	add("X|F0|((title:running)) NOT ((author:smith))")
	add("X|F0|(title:(\"running quick\")) AND (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) OR (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) NEAR (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) ADJ (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) XOR (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) AND_MAYBE (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) FILTER (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) AND_NOT (author:(\"smith jones\"))")
	add("X|F0|(title:(\"running quick\")) NOT (author:(\"smith jones\"))")
	return q
}

func diffBuildCorpus(t *testing.T, dbdir, queries string) {
	db, err := CreateGlass(dbdir)
	if err != nil {
		t.Fatal(err)
	}
	stem, err := NewStem("english")
	if err != nil {
		t.Fatal(err)
	}
	const N = 1500
	for i := 1; i <= N; i++ {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		if err := tg.SetStemmer(stem); err != nil {
			t.Fatal(err)
		}
		flags := TermGeneratorSpelling
		if i%7 == 0 {
			flags |= TermGeneratorCjkNgram
		}
		if err := tg.SetFlags(flags); err != nil {
			t.Fatal(err)
		}
		if err := tg.SetDatabase(db); err != nil {
			t.Fatal(err)
		}
		if err := tg.SetDocument(doc); err != nil {
			t.Fatal(err)
		}
		author := diffPick(diffAuthors)
		var title, body string
		if i%7 == 0 {
			title = diffPick(diffCjk)
			body = diffPick(diffCjk) + " " + diffPick(diffCjk)
		} else {
			title = diffWords(3 + diffRnd.Intn(6))
			body = diffWords(10 + diffRnd.Intn(50))
		}
		if err := tg.IndexTextWithPrefix(title, 2, "XT"); err != nil {
			t.Fatal(err)
		}
		if err := tg.IndexTextWithPrefix(author, 1, "XA"); err != nil {
			t.Fatal(err)
		}
		if err := tg.IndexText(body, 1); err != nil {
			t.Fatal(err)
		}
		if i%3 == 0 {
			if err := tg.IndexText(title, 1); err != nil {
				t.Fatal(err)
			}
		}
		if err := doc.SetData(fmt.Sprintf("doc %d", i)); err != nil {
			t.Fatal(err)
		}
		day := 1 + diffRnd.Intn(28)
		month := 1 + diffRnd.Intn(12)
		ser, err := SortableSerialise(float64(20200000 + month*100 + day))
		if err != nil {
			t.Fatal(err)
		}
		if err := doc.AddValue(0, string(ser)); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddValue(1, diffPick(diffCats)); err != nil {
			t.Fatal(err)
		}
		ser2, _ := SortableSerialise(float64(diffRnd.Intn(500)) + 0.5)
		if err := doc.AddValue(3, string(ser2)); err != nil {
			t.Fatal(err)
		}
		if i%5 == 0 {
			if err := doc.AddBooleanTerm("B:hidden"); err != nil {
				t.Fatal(err)
			}
		}
		if err := doc.AddTerm(fmt.Sprintf("Qid:%d", i), 1); err != nil {
			t.Fatal(err)
		}
		if i%11 == 0 {
			if err := doc.AddValue(5, "negative"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
		if i%200 == 0 {
			if err := db.Commit(); err != nil {
				t.Fatal(err)
			}
			if os.Getenv("XAPIAN_DIFF_NATCHK") != "" {
				diffNatCheck(t, dbdir, i)
			}
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("XAPIAN_DIFF_NATCHK") != "" {
		diffNatCheck(t, dbdir, 1500)
	}
	for _, p := range [][2]string{{"quick", "fast"}, {"cheap", "inexpensive"}, {"ship", "deliver"},
		{"search", "lookup"}, {"engine", "motor"}} {
		if err := db.AddSynonym(p[0], p[1]); err != nil {
			t.Fatal(err)
		}
		if err := db.AddSynonym(p[1], p[0]); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("XAPIAN_DIFF_NATCHK") != "" {
		diffNatCheck(t, dbdir, 1501)
	}
	for id := 3; id <= N; id += 17 {
		if err := db.DeleteDocument(uint(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("XAPIAN_DIFF_NATCHK") != "" {
		diffNatCheck(t, dbdir, 1502)
	}
	for id := 5; id <= N; id += 23 {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		if err := tg.SetStemmer(stem); err != nil {
			t.Fatal(err)
		}
		if err := tg.SetFlags(TermGeneratorSpelling); err != nil {
			t.Fatal(err)
		}
		if err := tg.SetDatabase(db); err != nil {
			t.Fatal(err)
		}
		if err := tg.SetDocument(doc); err != nil {
			t.Fatal(err)
		}
		if err := tg.IndexTextWithPrefix(diffWords(5), 2, "XT"); err != nil {
			t.Fatal(err)
		}
		if err := tg.IndexText(diffWords(20), 1); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddValue(1, diffPick(diffCats)); err != nil {
			t.Fatal(err)
		}
		if err := db.ReplaceDocument(uint(id), doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("XAPIAN_DIFF_NATCHK") != "" {
		diffNatCheck(t, dbdir, 1503)
	}
	for i := 0; i < 100; i++ {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		if err := tg.SetStemmer(stem); err != nil {
			t.Fatal(err)
		}
		if err := tg.SetDocument(doc); err != nil {
			t.Fatal(err)
		}
		if err := tg.IndexText(diffWords(15), 1); err != nil {
			t.Fatal(err)
		}
		if err := tg.IndexTextWithPrefix(diffPick(diffAuthors), 1, "XA"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("XAPIAN_DIFF_NATCHK") != "" {
		diffNatCheck(t, dbdir, 1504)
	}
	db.Close()
	// The base query set is written only when the file does not exist yet:
	// the file in diffwork/ also carries later additions (T11's 65 wildcard
	// vectors) that are not generated here.
	// 基础查询集仅在文件尚不存在时写入：diffwork/ 中的文件还包含后来追加的
	// 内容（T11 的 65 条通配符向量），这些内容不在此处生成。
	if _, err := os.Stat(queries); err != nil {
		if err := os.WriteFile(queries, []byte(strings.Join(diffQueries(), "\n")+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func diffFlagsFor(n int) QueryParserFlag {
	f := FlagDefault
	switch n {
	case 1:
		return f | FlagWildcard | FlagPureNot
	case 2:
		return f | FlagWildcard | FlagFuzzy | FlagPureNot | FlagBooleanAnyCase
	case 3:
		return f | FlagWildcard | FlagPartial | FlagPureNot
	case 4:
		return FlagBoolean | FlagLovehate | FlagWildcard | FlagPureNot | FlagNoPositions
	case 5:
		return f | FlagWildcard | FlagSynonym | FlagAutoSynonyms | FlagPureNot
	case 6:
		return f | FlagWildcard | FlagAutoMultiwordSynonyms | FlagPureNot
	case 7:
		return f | FlagSpellingCorrection | FlagWildcard
	case 8:
		return f | FlagCjkNgram | FlagWildcard
	case 9:
		return f | FlagWildcard | FlagNoProperNounHeuristic
	case 10:
		return f | FlagWildcard | FlagBooleanAnyCase
	}
	return f
}

func diffRunCorpus(t *testing.T, dbdir, queries, outPath string) {
	db, err := diffOpenDatabase(dbdir)
	if err != nil {
		t.Fatal(err)
	}
	stem, err := NewStem("english")
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(queries)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(out)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	idx := 0
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		fs := 0
		sortSlot := -1
		rev := false
		mode := 0
		q := line
		for len(q) > 0 {
			if q[0] == 'F' && len(q) > 1 && q[1] >= '0' && q[1] <= '9' {
				fs = int(q[1] - '0')
				p := strings.Index(q, "|")
				q = q[p+1:]
			} else if q[0] == 'S' {
				p := strings.Index(q, "|")
				fmt.Sscanf(q[:p], "S%d,%v", &sortSlot, &rev)
				q = q[p+1:]
			} else if strings.HasPrefix(q, "E|") {
				mode = 1
				q = q[2:]
			} else if strings.HasPrefix(q, "C|") {
				mode = 2
				q = q[2:]
			} else if strings.HasPrefix(q, "W|") {
				mode = 3
				q = q[2:]
			} else if strings.HasPrefix(q, "X|") {
				mode = 4
				q = q[2:]
			} else {
				break
			}
		}
		fmt.Fprintf(w, "Q %d %s\n", idx, line)
		qp, _ := NewQueryParser()
		if err := qp.SetDatabase(db); err != nil {
			t.Fatal(err)
		}
		if err := qp.SetStemmer(stem); err != nil {
			t.Fatal(err)
		}
		if err := qp.SetStemmingStrategy(StemSome); err != nil {
			t.Fatal(err)
		}
		if err := qp.AddPrefix("title", "XT"); err != nil {
			t.Fatal(err)
		}
		if err := qp.AddPrefix("author", "XA"); err != nil {
			t.Fatal(err)
		}
		if err := qp.SetDefaultOp(OpOr); err != nil {
			t.Fatal(err)
		}
		flags := diffFlagsFor(fs)
		if mode == 2 {
			// qdiff.cc adds FLAG_SPELLING_CORRECTION in CORR mode.
			// qdiff.cc 在 CORR 模式下会加上 FLAG_SPELLING_CORRECTION。
			flags |= FlagSpellingCorrection
		}
		query, err := qp.Parse(q, flags)
		if err != nil {
			fmt.Fprintf(w, "ERR %v\n", err)
			idx++
			continue
		}
		if mode == 2 {
			fmt.Fprintf(w, "CORR %s\n", qp.GetCorrectedQueryString())
			idx++
			continue
		}
		if mode == 4 {
			d := diffDescribe(query.node)
			if d == "()" {
				d = ""
			}
			fmt.Fprintf(w, "DESC Query(%s)\n", d)
			idx++
			continue
		}
		if mode == 3 {
			for _, tm := range db.AllTerms() {
				if strings.HasPrefix(tm, q) {
					fmt.Fprintf(w, "T %s %d\n", tm, db.TermFrequency(tm))
				}
			}
			idx++
			continue
		}
		enq, _ := NewEnquire(db)
		if err := enq.SetQuery(query); err != nil {
			t.Fatal(err)
		}
		if mode == 1 {
			ms, err := enq.GetMSet(0, 10)
			if err != nil {
				t.Fatal(err)
			}
			rset := NewRSet()
			for i := 0; i < ms.Len(); i++ {
				it, _ := ms.Item(i)
				rset.AddDocument(it.DocID)
			}
			eset, err := enq.GetESet(10, rset)
			if err != nil {
				fmt.Fprintf(w, "ERR %v\n", err)
			} else {
				for _, e := range eset.Terms() {
					fmt.Fprintf(w, "E %s %.12g\n", e.Term, e.Weight)
				}
			}
			idx++
			continue
		}
		if sortSlot >= 0 {
			if err := enq.SetSortByValue(ValueSlot(sortSlot), rev); err != nil {
				t.Fatal(err)
			}
		}
		ms, err := enq.GetMSet(0, 30)
		if err != nil {
			fmt.Fprintf(w, "ERR %v\n", err)
			idx++
			continue
		}
		fmt.Fprintf(w, "N %d %d %d\n", ms.GetMatchesLowerBound(), ms.GetMatchesEstimated(), ms.GetMatchesUpperBound())
		for i := 0; i < ms.Len(); i++ {
			it, _ := ms.Item(i)
			fmt.Fprintf(w, "R %d %.12g\n", it.DocID, it.Weight)
		}
		idx++
	}
	w.Flush()
	out.Close()
	db.Close()
}
