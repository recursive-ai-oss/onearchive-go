package zstd

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"sync"

	"recursiveai.org/go/onearchive/internal/core"
)

// TrainAlgorithm is how training finds the parts that samples share. Both are
// forms of COVER (Liao, Petri, Moffat and Wirth, "Effective construction of
// relative Lempel-Ziv dictionaries", 2016).
type TrainAlgorithm int

const (
	// FastCover counts substrings in a hash table, where some share an entry.
	// It is the default.
	FastCover TrainAlgorithm = iota
	// Cover counts every distinct substring by itself: slower and larger.
	Cover
)

// SegmentScore is what a substring found in n samples is worth when a segment
// of the dictionary is chosen.
type SegmentScore int

const (
	// ScoreSquareRoot scores the square root of n, which favours covering many
	// substrings. It is the default.
	ScoreSquareRoot SegmentScore = iota
	// ScoreFrequency scores n.
	ScoreFrequency
)

// CoverParameters are what one selection of dictionary content is made with.
type CoverParameters struct {
	SegmentSize int // bytes of each segment taken into the dictionary; default 256
	DmerSize    int // length of the substrings counted, 2 to 16; default 8
	Score       SegmentScore
}

const (
	// DefaultDictionarySize is the size of a trained dictionary unless
	// WithDictionarySize says otherwise.
	DefaultDictionarySize = 112640

	minDictionarySize  = 256
	maxDictionarySize  = 1 << 30
	maxSegmentSize     = 16 << 20
	minDmerSize        = 2
	maxDmerSize        = 16
	minTrainingBytes   = 8
	firstReservedAbove = 1 << 31
	lastReservedBelow  = 32767
)

type trainConfig struct {
	size        int
	id          uint32
	algorithm   TrainAlgorithm
	fixed       *CoverParameters
	segments    []int
	dmers       []int
	scores      []SegmentScore
	exhaustive  bool
	accel       int
	hashBits    int
	percent     int
	level       int
	maxScored   int
	maxTraining int
	workers     int
	invalid     error
}

// TrainOption configures dictionary training.
type TrainOption func(*trainConfig)

func (c *trainConfig) within(name string, v, min, max int) {
	if v < min || v > max {
		c.invalid = errors.New("zstd: " + name + " must be from " + strconv.Itoa(min) + " to " + strconv.Itoa(max) + ", not " + strconv.Itoa(v))
	}
}

// WithDictionarySize bounds the size of the dictionary, from 256 bytes to 1
// GiB; the default is DefaultDictionarySize.
func WithDictionarySize(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("dictionary size", n, minDictionarySize, maxDictionarySize)
		c.size = n
	}
}

// WithTrainingID gives the dictionary's id. 0, the default, derives one from the
// dictionary's bytes. The ids 1 to 32767 and 2^31 and above are reserved and
// refused (RFC 8878 5).
func WithTrainingID(id uint32) TrainOption {
	return func(c *trainConfig) {
		if err := checkTrainingID(id); err != nil {
			c.invalid = err
		}
		c.id = id
	}
}

func checkTrainingID(id uint32) error {
	if id != 0 && (id <= lastReservedBelow || id >= firstReservedAbove) {
		return core.Invalid(errors.New("zstd: reserved dictionary id " + strconv.FormatUint(uint64(id), 10)))
	}
	return nil
}

// WithAlgorithm chooses the algorithm; the default is FastCover.
func WithAlgorithm(a TrainAlgorithm) TrainOption {
	return func(c *trainConfig) {
		c.within("algorithm", int(a), int(FastCover), int(Cover))
		c.algorithm = a
	}
}

// WithParameters selects content with p and searches for no better parameters,
// which is much faster. Zero fields of p take their defaults.
func WithParameters(p CoverParameters) TrainOption {
	return func(c *trainConfig) {
		if p.SegmentSize == 0 {
			p.SegmentSize = 256
		}
		if p.DmerSize == 0 {
			p.DmerSize = 8
		}
		c.within("d-mer size", p.DmerSize, minDmerSize, maxDmerSize)
		c.within("segment size", p.SegmentSize, max(p.DmerSize, minDmerSize), maxSegmentSize)
		c.within("score", int(p.Score), int(ScoreSquareRoot), int(ScoreFrequency))
		c.fixed = &p
	}
}

// WithSegmentSizes sets the segment sizes the parameter search tries, in place
// of 32, 48, 64, 96, 128, 192, 256, 384, 512, 768, 1024, 1536 and 2048. Sizes
// below the d-mer size tried with them are passed over.
func WithSegmentSizes(n ...int) TrainOption {
	return func(c *trainConfig) {
		if len(n) == 0 {
			c.invalid = errors.New("zstd: no segment size to try")
		}
		for _, k := range n {
			c.within("segment size", k, 1, maxSegmentSize)
		}
		c.segments = slices.Clone(n)
	}
}

// WithDmerSizes sets the d-mer sizes the parameter search tries, each from 2 to
// 16, in place of 6 and 8.
func WithDmerSizes(n ...int) TrainOption {
	return func(c *trainConfig) {
		if len(n) == 0 {
			c.invalid = errors.New("zstd: no d-mer size to try")
		}
		for _, d := range n {
			c.within("d-mer size", d, minDmerSize, maxDmerSize)
		}
		c.dmers = slices.Clone(n)
	}
}

// WithScores sets the scores the parameter search tries, in place of
// ScoreSquareRoot alone.
func WithScores(s ...SegmentScore) TrainOption {
	return func(c *trainConfig) {
		if len(s) == 0 {
			c.invalid = errors.New("zstd: no score to try")
		}
		for _, v := range s {
			c.within("score", int(v), int(ScoreSquareRoot), int(ScoreFrequency))
		}
		c.scores = slices.Clone(s)
	}
}

// WithExhaustiveSearch tries every combination of parameters. By default the
// search follows the segment size that does best and tries only a few.
func WithExhaustiveSearch() TrainOption {
	return func(c *trainConfig) { c.exhaustive = true }
}

// WithAcceleration makes FastCover count only every n-th substring, from 1, the
// default, to 10. Cover ignores it.
func WithAcceleration(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("acceleration", n, 1, 10)
		c.accel = n
	}
}

// WithHashBits bounds the size of FastCover's table to 2^n entries, from 8 to
// 24; the default is 20. Small sample sets use less. Cover ignores it.
func WithHashBits(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("hash bits", n, 8, 24)
		c.hashBits = n
	}
}

// WithTrainingPercent sets the share of the samples the parameter search trains
// on, from 1 to 100, the rest judging the result; the default is 75. The
// samples are split into equal parts that take turns being held out. 100
// judges on the training samples themselves.
func WithTrainingPercent(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("training percent", n, 1, 100)
		c.percent = n
	}
}

// WithScoringLevel sets the compression level the parameter search judges
// content with, from 1 to MaxLevel; the default is 3.
func WithScoringLevel(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("scoring level", n, 1, MaxLevel)
		c.level = n
	}
}

// WithMaxScoringSamples bounds the held-out samples each candidate is judged
// on; the default is 2000. No more than 1 MiB of them is used in any case.
func WithMaxScoringSamples(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("maximum scoring samples", n, 1, 1<<30)
		c.maxScored = n
	}
}

// WithMaxTrainingBytes bounds how much of the samples is used; the default is
// 64 MiB. Above it, every n-th sample is taken.
func WithMaxTrainingBytes(n int) TrainOption {
	return func(c *trainConfig) {
		c.within("maximum training bytes", n, minTrainingBytes, 1<<30)
		c.maxTraining = n
	}
}

// WithTrainingWorkers sets how many candidates the parameter search judges at
// once: 0, the default, means runtime.GOMAXPROCS, up to 8. It never changes the
// dictionary.
func WithTrainingWorkers(n int) TrainOption {
	return func(c *trainConfig) {
		if n < 0 {
			c.invalid = errors.New("zstd: negative worker count " + strconv.Itoa(n))
		}
		c.workers = n
	}
}

func newTrainConfig(opts []TrainOption) (trainConfig, error) {
	c := trainConfig{
		size: DefaultDictionarySize, accel: 1, hashBits: 20, percent: 75, level: DefaultLevel,
		maxScored: 2000, maxTraining: 64 << 20,
		dmers: []int{6, 8}, scores: []SegmentScore{ScoreSquareRoot},
		segments: []int{32, 48, 64, 96, 128, 192, 256, 384, 512, 768, 1024, 1536, 2048},
	}
	for _, o := range opts {
		o(&c)
	}
	if c.invalid == nil && c.fixed == nil && slices.Max(c.segments) < slices.Min(c.dmers) {
		c.invalid = errors.New("zstd: every segment size to try is below every d-mer size")
	}
	return c, core.Invalid(c.invalid)
}

// Train makes a dictionary in the Zstandard dictionary format from samples of
// the content it is to help compress: many small pieces, each like what will
// later be compressed on its own. It chooses content from the parts the
// samples share and measures the entropy tables on samples.
//
// By default the parameters are searched for, which costs some seconds for a
// few megabytes of samples; WithParameters skips the search. The result depends
// only on the samples and the options. Samples of fewer than 8 bytes in all
// are an error matching ErrDictionary.
func Train(samples [][]byte, opts ...TrainOption) (*Dictionary, error) {
	return TrainContext(context.Background(), samples, opts...)
}

// TrainContext is Train, stopping with the context's error when ctx is done.
func TrainContext(ctx context.Context, samples [][]byte, opts ...TrainOption) (*Dictionary, error) {
	t, err := newTrainer(samples, opts)
	if err != nil {
		return nil, err
	}
	p, err := t.parameters(ctx)
	if err != nil {
		return nil, err
	}
	return t.dictionary(ctx, p)
}

// SearchParameters returns the parameters Train would select content with.
func SearchParameters(samples [][]byte, opts ...TrainOption) (CoverParameters, error) {
	return SearchParametersContext(context.Background(), samples, opts...)
}

// SearchParametersContext is SearchParameters, stopping with the context's
// error when ctx is done.
func SearchParametersContext(ctx context.Context, samples [][]byte, opts ...TrainOption) (CoverParameters, error) {
	t, err := newTrainer(samples, opts)
	if err != nil {
		return CoverParameters{}, err
	}
	return t.parameters(ctx)
}

// SelectContent chooses dictionary content as Train does, without the entropy
// tables: at most the dictionary size of bytes, the most useful last, to be
// used with NewDictionary or given to BuildDictionary.
func SelectContent(samples [][]byte, opts ...TrainOption) ([]byte, error) {
	return SelectContentContext(context.Background(), samples, opts...)
}

// SelectContentContext is SelectContent, stopping with the context's error when
// ctx is done.
func SelectContentContext(ctx context.Context, samples [][]byte, opts ...TrainOption) ([]byte, error) {
	t, err := newTrainer(samples, opts)
	if err != nil {
		return nil, err
	}
	p, err := t.parameters(ctx)
	if err != nil {
		return nil, err
	}
	all := t.fold(p.DmerSize, -1)
	return all.choose(p, t.cfg.size), ctx.Err()
}

// BuildDictionary makes a dictionary of chosen content, with entropy tables
// measured on samples. content is raw, at least 8 bytes, or a dictionary in the
// Zstandard format, whose content is kept and whose tables are replaced. id is
// as WithTrainingID takes it; 0 keeps the id of a dictionary given as content.
func BuildDictionary(content []byte, samples [][]byte, id uint32) (*Dictionary, error) {
	return BuildDictionaryContext(context.Background(), content, samples, id)
}

// BuildDictionaryContext is BuildDictionary, stopping with the context's error
// when ctx is done.
func BuildDictionaryContext(ctx context.Context, content []byte, samples [][]byte, id uint32) (*Dictionary, error) {
	if err := checkTrainingID(id); err != nil {
		return nil, err
	}
	if len(content) >= 4 && binary.LittleEndian.Uint32(content) == dictionaryMagic {
		d, err := ParseDictionary(content)
		if err != nil {
			return nil, err
		}
		content = d.content
		if id == 0 {
			id = d.id
		}
	}
	if len(content) < minRawContent {
		return nil, fmt.Errorf("zstd: a dictionary needs at least 8 bytes of content: %w", ErrDictionary)
	}
	var stats entropyStats
	if err := stats.measure(ctx, content, samples); err != nil {
		return nil, err
	}
	return assemble(stats.header(len(content)), content, id)
}

// trainer is the state of one training.
type trainer struct {
	cfg  trainConfig
	data []byte // the samples end to end
	ends []int  // where each ends

	groups int   // the parts the samples are held out in
	group  []int // the part of each sample

	mu     sync.Mutex
	counts map[int]*dmers // by d-mer size
	folds  map[[2]int]*fold
}

func newTrainer(samples [][]byte, opts []TrainOption) (*trainer, error) {
	cfg, err := newTrainConfig(opts)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, s := range samples {
		total += len(s)
	}
	kept := make([][]byte, 0, len(samples))
	for _, s := range samples {
		if len(s) > 0 {
			kept = append(kept, s)
		}
	}
	step := 1
	if total > cfg.maxTraining {
		step = (total-1)/cfg.maxTraining + 1
	}
	t := &trainer{cfg: cfg, counts: map[int]*dmers{}, folds: map[[2]int]*fold{}}
	for i := 0; i < len(kept) && len(t.data) < cfg.maxTraining; i += step {
		s := kept[i]
		t.data = append(t.data, s[:min(len(s), cfg.maxTraining-len(t.data))]...)
		t.ends = append(t.ends, len(t.data))
	}
	if len(t.data) < minTrainingBytes {
		return nil, fmt.Errorf("zstd: training needs at least 8 bytes of samples: %w", ErrDictionary)
	}
	t.split()
	return t, nil
}

// split deals the samples into groups, by blocks of neighbours: neighbouring
// samples tend to be alike.
func (t *trainer) split() {
	n := len(t.ends)
	t.groups, t.group = 1, make([]int, n)
	if t.cfg.percent == 100 {
		return
	}
	groups := (100 + (100 - t.cfg.percent) - 1) / (100 - t.cfg.percent)
	block := max(1, n/16)
	size := make([]int, groups)
	for i := range t.group {
		g := i / block % groups
		t.group[i] = g
		size[g] += len(t.sample(i))
	}
	for _, s := range size {
		if s == 0 || len(t.data)-s < minTrainingBytes {
			clear(t.group)
			return
		}
	}
	t.groups = groups
}

func (t *trainer) sample(i int) []byte {
	from := 0
	if i > 0 {
		from = t.ends[i-1]
	}
	return t.data[from:t.ends[i]:t.ends[i]]
}

// scoredFolds returns how many folds judge a candidate.
func (t *trainer) scoredFolds() int {
	switch {
	case len(t.data) <= 1<<20:
		return min(t.groups, 4)
	case len(t.data) <= 4<<20:
		return min(t.groups, 2)
	}
	return 1
}

// held returns the samples fold f judges on, thinned to the limits.
func (t *trainer) held(f, maxSamples, maxBytes int) [][]byte {
	var all [][]byte
	bytes := 0
	for i := range t.ends {
		if t.groups == 1 || t.group[i] == f {
			s := t.sample(i)
			all = append(all, s)
			bytes += len(s)
		}
	}
	step := max(1, (len(all)+maxSamples-1)/maxSamples, (bytes+maxBytes-1)/maxBytes)
	n := 0
	for i := 0; i < len(all); i += step {
		all[n] = all[i]
		n++
	}
	return all[:n]
}

// candidate parameters are numbered by d-mer size, then score, then segment
// size. A variant is one d-mer size and score.
type variant struct {
	d     int
	score SegmentScore
	ks    []int
	first int // the number of its first candidate
}

func (t *trainer) variants() (v []variant, total int) {
	distinct := func(s []int) []int {
		s = slices.Clone(s)
		slices.Sort(s)
		return slices.Compact(s)
	}
	scores := slices.Clone(t.cfg.scores)
	slices.Sort(scores)
	for _, d := range distinct(t.cfg.dmers) {
		ks := distinct(t.cfg.segments)
		ks = ks[sortedFrom(ks, d):]
		for _, s := range slices.Compact(scores) {
			if len(ks) > 0 {
				v = append(v, variant{d, s, ks, total})
				total += len(ks)
			}
		}
	}
	return v, total
}

func sortedFrom(s []int, v int) int {
	i, _ := slices.BinarySearch(s, v)
	return i
}

// parameters returns the fixed parameters, or searches for the candidate whose
// content compresses the held-out samples smallest.
func (t *trainer) parameters(ctx context.Context) (CoverParameters, error) {
	if t.cfg.fixed != nil {
		return *t.cfg.fixed, ctx.Err()
	}
	v, total := t.variants()
	at := func(i int) CoverParameters {
		for _, c := range v {
			if i < c.first+len(c.ks) {
				return CoverParameters{c.ks[i-c.first], c.d, c.score}
			}
		}
		panic("zstd: no such candidate")
	}
	if total == 1 {
		return at(0), ctx.Err()
	}
	scored := map[int]int64{}
	best := -1
	score := func(ids ...int) error {
		var todo []int
		for _, i := range ids {
			if _, ok := scored[i]; !ok && !slices.Contains(todo, i) {
				todo = append(todo, i)
			}
		}
		totals, err := t.judge(ctx, todo, at)
		if err != nil {
			return err
		}
		for n, i := range todo {
			scored[i] = totals[n]
			if best < 0 || totals[n] < scored[best] || totals[n] == scored[best] && i < best {
				best = i
			}
		}
		return nil
	}
	if t.cfg.exhaustive || total <= 6 {
		all := make([]int, total)
		for i := range all {
			all[i] = i
		}
		err := score(all...)
		if err != nil {
			return CoverParameters{}, err
		}
		return at(best), nil
	}
	lead := 0
	for i, c := range v {
		if c.d <= 8 && c.d > v[lead].d {
			lead = i
		}
	}
	c := v[lead]
	m := len(c.ks) - 1
	if err := score(c.first+m/6, c.first+3*m/6, c.first+5*m/6); err != nil {
		return CoverParameters{}, err
	}
	// Climb from the best size while a neighbour is clearly better.
	for {
		from, was := best, scored[best]
		var next []int
		for _, i := range []int{from - 1, from + 1} {
			if i >= c.first && i <= c.first+m {
				next = append(next, i)
			}
		}
		if err := score(next...); err != nil {
			return CoverParameters{}, err
		}
		if (was-scored[best])*400 < was || best == from {
			break
		}
	}
	// Large sample sets try no other d-mer size or score.
	if len(t.data) <= 4<<20 {
		k := c.ks[best-c.first]
		var others []int
		for i, o := range v {
			if i == lead {
				continue
			}
			near := 0
			for j := range o.ks {
				if abs(o.ks[j]-k) < abs(o.ks[near]-k) {
					near = j
				}
			}
			others = append(others, o.first+near)
		}
		if err := score(others...); err != nil {
			return CoverParameters{}, err
		}
	}
	return at(best), nil
}

func abs(v int) int { return max(v, -v) }

// judge returns, for each candidate, the size of the held-out samples
// compressed with the content it selects.
func (t *trainer) judge(ctx context.Context, ids []int, at func(int) CoverParameters) ([]int64, error) {
	workers := t.cfg.workers
	if workers == 0 {
		workers = min(runtime.GOMAXPROCS(0), 8)
	}
	totals := make([]int64, len(ids))
	busy := make(chan struct{}, min(workers, maxWorkers))
	var wg sync.WaitGroup
	for n, id := range ids {
		select {
		case busy <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-busy }()
			totals[n] = t.judgeOne(ctx, at(id))
		}()
	}
	wg.Wait()
	return totals, ctx.Err()
}

// contentBudget leaves room in the dictionary for its tables.
func (t *trainer) contentBudget() int {
	return t.cfg.size - min(350, t.cfg.size/2)
}

func (t *trainer) judgeOne(ctx context.Context, p CoverParameters) (total int64) {
	var out []byte
	for f := range t.scoredFolds() {
		if ctx.Err() != nil {
			return 0
		}
		content := t.fold(p.DmerSize, f).choose(p, t.contentBudget())
		d := &Dictionary{data: content, content: content}
		for _, s := range t.held(f, t.cfg.maxScored, 1<<20) {
			if ctx.Err() != nil {
				return 0
			}
			// The options are valid: there is no error to have.
			out, _ = Compress(out[:0], s, t.cfg.level, WithWriterDictionary(d))
			total += int64(len(out))
		}
	}
	return total
}

// dictionary selects content with p and measures tables for it.
func (t *trainer) dictionary(ctx context.Context, p CoverParameters) (*Dictionary, error) {
	all := t.fold(p.DmerSize, -1)
	budget := t.contentBudget()
	var stats entropyStats
	// The tables are measured on samples the content was not cut from:
	// otherwise almost every sample would be one long match.
	if t.groups == 1 {
		if err := stats.measure(ctx, all.choose(p, budget), t.held(0, 20000, 8<<20)); err != nil {
			return nil, err
		}
	} else {
		folds := min(t.groups, 4)
		if len(t.data) > 24<<20 {
			folds = 1
		}
		for f := range folds {
			content := t.fold(p.DmerSize, f).choose(p, budget)
			if err := stats.measure(ctx, content, t.held(f, 20000, 8<<20)); err != nil {
				return nil, err
			}
		}
	}
	content := all.choose(p, budget)
	header := stats.header(len(content))
	if len(header)+minRawContent > t.cfg.size {
		// Too small a dictionary for measured tables: take the plain ones.
		var none entropyStats
		header = none.header(len(content))
	}
	if room := t.cfg.size - len(header); room != budget {
		content = all.choose(p, room)
		if len(content) > room {
			content = content[len(content)-room:]
		}
	}
	return assemble(header, content, t.cfg.id)
}

// String returns the name of the value: "fastcover" or "cover",
// or "unknown" for a value that is none of the constants.
func (a TrainAlgorithm) String() string {
	names := [...]string{"fastcover", "cover"}
	if int(a) < len(names) {
		return names[a]
	}
	return "unknown"
}

// String returns the name of the value: "square root" or "frequency",
// or "unknown" for a value that is none of the constants.
func (s SegmentScore) String() string {
	names := [...]string{"square root", "frequency"}
	if int(s) < len(names) {
		return names[s]
	}
	return "unknown"
}
