package demo

import (
	"fmt"
	"math/rand/v2"
	"strings"

	"github.com/Arpan7125/baant/internal/pieces"
)

type sample struct {
	name   string
	about  string
	data   []byte
	owners []int // index of the students who have it at the start
}

// samples are invented. Nobody's real notes are in here.
var samples = []sample{
	{"Operating systems notes.txt", "Only Asha had it at the start", notes(40), []int{1}},
	{"Physics lab readings.csv", "Bilal and Chitra had it at the start", readings(24), []int{2, 3}},
	{"Old question papers.txt", "Only Dev had it at the start", questions(32), []int{4}},
}

func fill(count int, seed uint64, first string, line func(i int, r *rand.Rand) string) []byte {
	r := rand.New(rand.NewPCG(seed, seed))
	size := count*pieces.MinSize - 1000
	var b strings.Builder
	b.WriteString(first)
	for i := 1; b.Len() < size; i++ {
		b.WriteString(line(i, r))
	}
	return []byte(b.String()[:size])
}

func pick(r *rand.Rand, from ...string) string { return from[r.IntN(len(from))] }

func notes(count int) []byte {
	return fill(count, 1, "OPERATING SYSTEMS: SAMPLE NOTES\nInvented by a program for the Baant demo.\n\n", func(i int, r *rand.Rand) string {
		return fmt.Sprintf("%d. %s %s %s.\n", i,
			pick(r, "The scheduler", "A page table", "A mutex", "The file system", "An interrupt", "The kernel", "A process"),
			pick(r, "keeps track of", "waits for", "protects", "hands over", "shares", "gives back"),
			pick(r, "memory that several threads use", "the next process in the queue", "blocks on the disk", "the processor", "a page that is not in memory", "an open file"))
	})
}

func readings(count int) []byte {
	return fill(count, 2, "reading,time_s,voltage_v,current_a\n", func(i int, r *rand.Rand) string {
		v := 1 + r.Float64()*11
		return fmt.Sprintf("%d,%.1f,%.3f,%.4f\n", i, float64(i)*0.5, v, v/47+r.Float64()*0.002)
	})
}

func questions(count int) []byte {
	return fill(count, 3, "OLD QUESTION PAPERS: SAMPLE\nInvented by a program for the Baant demo.\n\n", func(i int, r *rand.Rand) string {
		return fmt.Sprintf("Q%d. %s %s. [%d marks]\n", i,
			pick(r, "Explain", "Compare two kinds of", "Draw and label", "Give an example of", "List the limits of"),
			pick(r, "a binary search tree", "a hash table", "normal forms in a database", "a TCP connection", "a deadlock", "an index", "recursion"),
			2+r.IntN(4)*2)
	})
}
