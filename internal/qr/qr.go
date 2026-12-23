// Package qr encodes short texts as QR codes (ISO/IEC 18004). It covers what
// the two-factor setup page needs: byte mode, error correction level M and
// versions 1 to 20, which hold up to 666 bytes.
package qr

import (
	"errors"
	"fmt"
	"strings"
)

// ErrTooLong is returned for texts that don't fit in the largest version.
var ErrTooLong = errors.New("text is too long for a QR code")

// QuietZone is the blank margin scanners need around a code, in modules.
const QuietZone = 4

const maxVersion = 20

// Error correction level M, by version (index 0 is unused).
var (
	eccPerBlock = [maxVersion + 1]int{0, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26}
	blockCount  = [maxVersion + 1]int{0, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16}
)

// Code is a QR code: Size by Size modules, dark or light.
type Code struct {
	Size     int
	dark     [][]bool
	function [][]bool // finder, timing, alignment, format and version modules
}

// Dark reports whether the module at column x, row y is dark.
func (c *Code) Dark(x, y int) bool { return c.dark[y][x] }

// ViewSize is the width of the code with its quiet zone, for an SVG viewBox.
func (c *Code) ViewSize() int { return c.Size + 2*QuietZone }

// Path is the dark modules as SVG path data, offset by the quiet zone.
func (c *Code) Path() string {
	var b strings.Builder
	for y := range c.Size {
		for x := 0; x < c.Size; x++ {
			start := x
			for x < c.Size && c.dark[y][x] {
				x++
			}
			if n := x - start; n > 0 {
				fmt.Fprintf(&b, "M%d,%dh%dv1h-%dz", start+QuietZone, y+QuietZone, n, n)
			}
		}
	}
	return b.String()
}

// Encode returns the smallest QR code that holds text.
func Encode(text string) (*Code, error) {
	version := 1
	for ; version <= maxVersion; version++ {
		if 4+countBits(version)+8*len(text) <= 8*dataCodewords(version) {
			break
		}
	}
	if version > maxVersion {
		return nil, ErrTooLong
	}

	c := &Code{Size: 17 + 4*version}
	for range c.Size {
		c.dark = append(c.dark, make([]bool, c.Size))
		c.function = append(c.function, make([]bool, c.Size))
	}
	c.drawFunctionPatterns(version)
	c.drawCodewords(addErrorCorrection(version, encodeData(version, text)))

	best, bestPenalty := 0, -1
	for mask := range 8 {
		c.applyMask(mask)
		c.drawFormat(mask)
		if p := c.penalty(); bestPenalty < 0 || p < bestPenalty {
			best, bestPenalty = mask, p
		}
		c.applyMask(mask) // applying a mask twice removes it
	}
	c.applyMask(best)
	c.drawFormat(best)
	return c, nil
}

// ---- data ----

// countBits is the length of byte mode's character count field.
func countBits(version int) int {
	if version < 10 {
		return 8
	}
	return 16
}

// rawModules is how many modules are left for data and error correction.
func rawModules(version int) int {
	n := (16*version+128)*version + 64
	if version >= 2 {
		align := version/7 + 2
		n -= (25*align-10)*align - 55
		if version >= 7 {
			n -= 36
		}
	}
	return n
}

func dataCodewords(version int) int {
	return rawModules(version)/8 - eccPerBlock[version]*blockCount[version]
}

func encodeData(version int, text string) []byte {
	var bits []bool
	add := func(value, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, value>>i&1 == 1)
		}
	}
	add(4, 4) // byte mode
	add(len(text), countBits(version))
	for i := range len(text) {
		add(int(text[i]), 8)
	}
	capacity := 8 * dataCodewords(version)
	add(0, min(4, capacity-len(bits))) // terminator
	add(0, (8-len(bits)%8)%8)
	for pad := 0xEC; len(bits) < capacity; pad ^= 0xEC ^ 0x11 {
		add(pad, 8)
	}
	out := make([]byte, len(bits)/8)
	for i, bit := range bits {
		if bit {
			out[i/8] |= 1 << (7 - i%8)
		}
	}
	return out
}

// addErrorCorrection splits data into blocks, appends each block's
// Reed-Solomon codewords and interleaves them all.
func addErrorCorrection(version int, data []byte) []byte {
	blocks, ecc := blockCount[version], eccPerBlock[version]
	total := rawModules(version) / 8
	short := blocks - total%blocks // blocks with one data codeword fewer
	shortLen := total/blocks - ecc

	divisor := rsDivisor(ecc)
	dataBlocks, eccBlocks := make([][]byte, blocks), make([][]byte, blocks)
	for i := range blocks {
		n := shortLen
		if i >= short {
			n++
		}
		dataBlocks[i], data = data[:n], data[n:]
		eccBlocks[i] = rsRemainder(dataBlocks[i], divisor)
	}
	out := make([]byte, 0, total)
	for i := range shortLen + 1 {
		for _, b := range dataBlocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := range ecc {
		for _, b := range eccBlocks {
			out = append(out, b[i])
		}
	}
	return out
}

// gfMul multiplies in GF(2^8) modulo x^8 + x^4 + x^3 + x^2 + 1.
func gfMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		carry := z >> 7
		z = z<<1 ^ carry*0x1D
		z ^= (y >> i & 1) * x
	}
	return z
}

// rsDivisor is the generator polynomial of the given degree, without its
// leading 1, highest power first.
func rsDivisor(degree int) []byte {
	out := make([]byte, degree)
	out[degree-1] = 1
	root := byte(1)
	for range degree {
		for i := range out {
			out[i] = gfMul(out[i], root)
			if i+1 < degree {
				out[i] ^= out[i+1]
			}
		}
		root = gfMul(root, 2)
	}
	return out
}

func rsRemainder(data, divisor []byte) []byte {
	out := make([]byte, len(divisor))
	for _, b := range data {
		factor := b ^ out[0]
		copy(out, out[1:])
		out[len(out)-1] = 0
		for i, d := range divisor {
			out[i] ^= gfMul(d, factor)
		}
	}
	return out
}

// ---- drawing ----

func (c *Code) setFunction(x, y int, dark bool) {
	c.dark[y][x], c.function[y][x] = dark, true
}

func (c *Code) drawFunctionPatterns(version int) {
	for i := range c.Size {
		c.setFunction(6, i, i%2 == 0)
		c.setFunction(i, 6, i%2 == 0)
	}
	c.drawFinder(3, 3)
	c.drawFinder(c.Size-4, 3)
	c.drawFinder(3, c.Size-4)

	pos := alignmentPositions(version)
	last := len(pos) - 1
	for i, x := range pos {
		for j, y := range pos {
			if i == 0 && j == 0 || i == 0 && j == last || i == last && j == 0 {
				continue // a finder pattern is there
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					c.setFunction(x+dx, y+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	c.drawFormat(0) // reserves the modules; redrawn once the mask is known
	c.drawVersion(version)
}

// drawFinder draws a finder pattern and its separator around a center.
func (c *Code) drawFinder(cx, cy int) {
	for dy := -4; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			x, y := cx+dx, cy+dy
			if x < 0 || x >= c.Size || y < 0 || y >= c.Size {
				continue
			}
			d := max(abs(dx), abs(dy))
			c.setFunction(x, y, d != 2 && d != 4)
		}
	}
}

func alignmentPositions(version int) []int {
	if version == 1 {
		return nil
	}
	n := version/7 + 2
	step := (version*8 + n*3 + 5) / (n*4 - 4) * 2
	out := make([]int, n)
	out[0] = 6
	for i, at := n-1, version*4+10; i > 0; i, at = i-1, at-step {
		out[i] = at
	}
	return out
}

func (c *Code) drawFormat(mask int) {
	// Level M is 00, so the data is the mask alone.
	rem := mask
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (mask<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 == 1 }

	for i := range 6 {
		c.setFunction(8, i, bit(i))
	}
	c.setFunction(8, 7, bit(6))
	c.setFunction(8, 8, bit(7))
	c.setFunction(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		c.setFunction(14-i, 8, bit(i))
	}
	for i := range 8 {
		c.setFunction(c.Size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		c.setFunction(8, c.Size-15+i, bit(i))
	}
	c.setFunction(8, c.Size-8, true)
}

func (c *Code) drawVersion(version int) {
	if version < 7 {
		return
	}
	rem := version
	for range 12 {
		rem = rem<<1 ^ (rem>>11)*0x1F25
	}
	bits := version<<12 | rem
	for i := range 18 {
		a, b := c.Size-11+i%3, i/3
		dark := bits>>i&1 == 1
		c.setFunction(a, b, dark)
		c.setFunction(b, a, dark)
	}
}

// drawCodewords fills the free modules in two-column strips from the right,
// going up and down in turn.
func (c *Code) drawCodewords(data []byte) {
	i := 0
	for right := c.Size - 1; right >= 1; right -= 2 {
		if right == 6 { // the vertical timing pattern
			right = 5
		}
		for v := range c.Size {
			for j := range 2 {
				x, y := right-j, v
				if (right+1)&2 == 0 {
					y = c.Size - 1 - v
				}
				if !c.function[y][x] && i < 8*len(data) {
					c.dark[y][x] = data[i/8]>>(7-i%8)&1 == 1
					i++
				}
			}
		}
	}
}

func (c *Code) applyMask(mask int) {
	for y := range c.Size {
		for x := range c.Size {
			var invert bool
			switch mask {
			case 0:
				invert = (x+y)%2 == 0
			case 1:
				invert = y%2 == 0
			case 2:
				invert = x%3 == 0
			case 3:
				invert = (x+y)%3 == 0
			case 4:
				invert = (x/3+y/2)%2 == 0
			case 5:
				invert = x*y%2+x*y%3 == 0
			case 6:
				invert = (x*y%2+x*y%3)%2 == 0
			case 7:
				invert = ((x+y)%2+x*y%3)%2 == 0
			}
			if invert && !c.function[y][x] {
				c.dark[y][x] = !c.dark[y][x]
			}
		}
	}
}

// penalty scores how hard the code is to scan. Any mask gives a valid code;
// the lowest score reads best.
func (c *Code) penalty() int {
	score, darkCount := 0, 0
	finder := [11]bool{true, false, true, true, true, false, true}
	line := func(at func(int) bool) {
		run := 0
		for i := range c.Size {
			if i > 0 && at(i) == at(i-1) {
				run++
			} else {
				run = 1
			}
			if run == 5 {
				score += 3
			} else if run > 5 {
				score++
			}
			if i+11 <= c.Size {
				forward, backward := true, true
				for k := range 11 {
					forward = forward && at(i+k) == finder[k]
					backward = backward && at(i+k) == finder[10-k]
				}
				if forward {
					score += 40
				}
				if backward {
					score += 40
				}
			}
		}
	}
	for i := range c.Size {
		line(func(j int) bool { return c.dark[i][j] })
		line(func(j int) bool { return c.dark[j][i] })
	}
	for y := range c.Size {
		for x := range c.Size {
			d := c.dark[y][x]
			if d {
				darkCount++
			}
			if x+1 < c.Size && y+1 < c.Size && d == c.dark[y][x+1] && d == c.dark[y+1][x] && d == c.dark[y+1][x+1] {
				score += 3
			}
		}
	}
	total := c.Size * c.Size
	return score + abs(darkCount*20-total*10)/total*10
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
