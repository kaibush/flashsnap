//go:build linux

package x11

import "math"

const (
	fontWidth  = 8
	fontHeight = 12
)

// font8x12 holds crisp hand-crafted 8x12 bitmap glyphs for printable ASCII 0x20..0x7E.
// Bit 7 (0x80) is the leftmost pixel (col 0), bit 0 (0x01) is col 7 (always 0 for spacing).
// Uppercase and digits occupy rows 1..9 (baseline = row 9); descenders extend to rows 10..11.
var font8x12 = [95][fontHeight]uint8{
	// 0x20 ' '
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x21 '!'
	{
		0b00000000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00010000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x22 '"'
	{
		0b00000000,
		0b00100100,
		0b00100100,
		0b00100100,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x23 '#'
	{
		0b00000000,
		0b00000000,
		0b00100100,
		0b00100100,
		0b01111110,
		0b00100100,
		0b00100100,
		0b01111110,
		0b00100100,
		0b00100100,
		0b00000000,
		0b00000000,
	},
	// 0x24 '$'
	{
		0b00000000,
		0b00010000,
		0b00111100,
		0b01010010,
		0b01010000,
		0b00111100,
		0b00010010,
		0b00010010,
		0b01010010,
		0b00111100,
		0b00010000,
		0b00000000,
	},
	// 0x25 '%'
	{
		0b00000000,
		0b00000000,
		0b01100010,
		0b01100100,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00100000,
		0b00100110,
		0b01000110,
		0b00000000,
		0b00000000,
	},
	// 0x26 '&'
	{
		0b00000000,
		0b00111000,
		0b01000100,
		0b01000100,
		0b00111000,
		0b01010000,
		0b01001010,
		0b01000100,
		0b01000100,
		0b00111010,
		0b00000000,
		0b00000000,
	},
	// 0x27 '\''
	{
		0b00000000,
		0b00011000,
		0b00011000,
		0b00010000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x28 '('
	{
		0b00000000,
		0b00001000,
		0b00010000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00010000,
		0b00001000,
		0b00000000,
	},
	// 0x29 ')'
	{
		0b00000000,
		0b00100000,
		0b00010000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00010000,
		0b00100000,
		0b00000000,
	},
	// 0x2A '*'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00010000,
		0b01010100,
		0b00111000,
		0b01010100,
		0b00010000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x2B '+'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00010000,
		0b00010000,
		0b01111100,
		0b00010000,
		0b00010000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x2C ','
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00010000,
		0b00100000,
	},
	// 0x2D '-'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01111100,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x2E '.'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x2F '/'
	{
		0b00000000,
		0b00000010,
		0b00000100,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00010000,
		0b00100000,
		0b01000000,
		0b01000000,
		0b00000000,
		0b00000000,
	},
	// 0x30 '0'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000110,
		0b01001010,
		0b01010010,
		0b01100010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x31 '1'
	{
		0b00000000,
		0b00011000,
		0b00111000,
		0b01011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b01111110,
		0b00000000,
		0b00000000,
	},
	// 0x32 '2'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b00000010,
		0b00000100,
		0b00011000,
		0b00100000,
		0b01000000,
		0b01111110,
		0b00000000,
		0b00000000,
	},
	// 0x33 '3'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b00000010,
		0b00000100,
		0b00011100,
		0b00000010,
		0b00000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x34 '4'
	{
		0b00000000,
		0b00000100,
		0b00001100,
		0b00010100,
		0b00100100,
		0b01000100,
		0b01111110,
		0b00000100,
		0b00000100,
		0b00000100,
		0b00000000,
		0b00000000,
	},
	// 0x35 '5'
	{
		0b00000000,
		0b01111110,
		0b01000000,
		0b01000000,
		0b01111100,
		0b00000010,
		0b00000010,
		0b00000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x36 '6'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x37 '7'
	{
		0b00000000,
		0b01111110,
		0b01000010,
		0b00000010,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00000000,
		0b00000000,
	},
	// 0x38 '8'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x39 '9'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000010,
		0b00000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x3A ':'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x3B ';'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00010000,
		0b00100000,
	},
	// 0x3C '<'
	{
		0b00000000,
		0b00000000,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00100000,
		0b00010000,
		0b00001000,
		0b00000100,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x3D '='
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01111100,
		0b00000000,
		0b00000000,
		0b01111100,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x3E '>'
	{
		0b00000000,
		0b00000000,
		0b00100000,
		0b00010000,
		0b00001000,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00100000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x3F '?'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b00000100,
		0b00011000,
		0b00010000,
		0b00000000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x40 '@'
	{
		0b00000000,
		0b00111000,
		0b01000100,
		0b10011010,
		0b10101010,
		0b10101010,
		0b10011100,
		0b10000000,
		0b01000100,
		0b00111000,
		0b00000000,
		0b00000000,
	},
	// 0x41 'A'
	{
		0b00000000,
		0b00011000,
		0b00100100,
		0b01000010,
		0b01000010,
		0b01111110,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x42 'B'
	{
		0b00000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111100,
		0b00000000,
		0b00000000,
	},
	// 0x43 'C'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x44 'D'
	{
		0b00000000,
		0b01111000,
		0b01000100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000100,
		0b01111000,
		0b00000000,
		0b00000000,
	},
	// 0x45 'E'
	{
		0b00000000,
		0b01111110,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01111100,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01111110,
		0b00000000,
		0b00000000,
	},
	// 0x46 'F'
	{
		0b00000000,
		0b01111110,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01111100,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b00000000,
		0b00000000,
	},
	// 0x47 'G'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000000,
		0b01000000,
		0b01001110,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000000,
		0b00000000,
	},
	// 0x48 'H'
	{
		0b00000000,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111110,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x49 'I'
	{
		0b00000000,
		0b00111100,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x4A 'J'
	{
		0b00000000,
		0b00011110,
		0b00000100,
		0b00000100,
		0b00000100,
		0b00000100,
		0b00000100,
		0b01000100,
		0b01000100,
		0b00111000,
		0b00000000,
		0b00000000,
	},
	// 0x4B 'K'
	{
		0b00000000,
		0b01000010,
		0b01000100,
		0b01001000,
		0b01010000,
		0b01100000,
		0b01010000,
		0b01001000,
		0b01000100,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x4C 'L'
	{
		0b00000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01111110,
		0b00000000,
		0b00000000,
	},
	// 0x4D 'M'
	{
		0b00000000,
		0b10000010,
		0b11000110,
		0b10101010,
		0b10010010,
		0b10000010,
		0b10000010,
		0b10000010,
		0b10000010,
		0b10000010,
		0b00000000,
		0b00000000,
	},
	// 0x4E 'N'
	{
		0b00000000,
		0b01000010,
		0b01100010,
		0b01100010,
		0b01010010,
		0b01001010,
		0b01000110,
		0b01000110,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x4F 'O'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x50 'P'
	{
		0b00000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111100,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b00000000,
		0b00000000,
	},
	// 0x51 'Q'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01001010,
		0b01000100,
		0b00111010,
		0b00000000,
		0b00000000,
	},
	// 0x52 'R'
	{
		0b00000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111100,
		0b01001000,
		0b01000100,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x53 'S'
	{
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000000,
		0b01000000,
		0b00111100,
		0b00000010,
		0b00000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x54 'T'
	{
		0b00000000,
		0b01111110,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x55 'U'
	{
		0b00000000,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x56 'V'
	{
		0b00000000,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00100100,
		0b00100100,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x57 'W'
	{
		0b00000000,
		0b10000010,
		0b10000010,
		0b10000010,
		0b10000010,
		0b10000010,
		0b10010010,
		0b10101010,
		0b11000110,
		0b10000010,
		0b00000000,
		0b00000000,
	},
	// 0x58 'X'
	{
		0b00000000,
		0b01000010,
		0b01000010,
		0b00100100,
		0b00100100,
		0b00011000,
		0b00100100,
		0b00100100,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x59 'Y'
	{
		0b00000000,
		0b01000010,
		0b01000010,
		0b00100100,
		0b00100100,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x5A 'Z'
	{
		0b00000000,
		0b01111110,
		0b00000010,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00100000,
		0b01000000,
		0b01000000,
		0b01111110,
		0b00000000,
		0b00000000,
	},
	// 0x5B '['
	{
		0b00000000,
		0b00111000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00100000,
		0b00111000,
		0b00000000,
	},
	// 0x5C '\\'
	{
		0b00000000,
		0b01000000,
		0b00100000,
		0b00100000,
		0b00010000,
		0b00001000,
		0b00001000,
		0b00000100,
		0b00000010,
		0b00000010,
		0b00000000,
		0b00000000,
	},
	// 0x5D ']'
	{
		0b00000000,
		0b00111000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00111000,
		0b00000000,
	},
	// 0x5E '^'
	{
		0b00000000,
		0b00010000,
		0b00101000,
		0b01000100,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x5F '_'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01111110,
		0b00000000,
	},
	// 0x60 '`'
	{
		0b00000000,
		0b00100000,
		0b00010000,
		0b00001000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
	// 0x61 'a'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111100,
		0b00000010,
		0b00111110,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000000,
		0b00000000,
	},
	// 0x62 'b'
	{
		0b00000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111100,
		0b00000000,
		0b00000000,
	},
	// 0x63 'c'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000000,
		0b01000000,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x64 'd'
	{
		0b00000000,
		0b00000010,
		0b00000010,
		0b00000010,
		0b00111110,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000000,
		0b00000000,
	},
	// 0x65 'e'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111100,
		0b01000010,
		0b01111110,
		0b01000000,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x66 'f'
	{
		0b00000000,
		0b00001100,
		0b00010010,
		0b00010000,
		0b01111100,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00000000,
		0b00000000,
	},
	// 0x67 'g'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111110,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000010,
		0b01000010,
		0b00111100,
	},
	// 0x68 'h'
	{
		0b00000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x69 'i'
	{
		0b00000000,
		0b00000000,
		0b00011000,
		0b00000000,
		0b00111000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x6A 'j'
	{
		0b00000000,
		0b00000000,
		0b00001100,
		0b00000000,
		0b00011100,
		0b00001100,
		0b00001100,
		0b00001100,
		0b00001100,
		0b00001100,
		0b01001100,
		0b00111000,
	},
	// 0x6B 'k'
	{
		0b00000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000100,
		0b01001000,
		0b01110000,
		0b01001000,
		0b01000100,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x6C 'l'
	{
		0b00000000,
		0b00111000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00011000,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x6D 'm'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b11101100,
		0b10010010,
		0b10010010,
		0b10010010,
		0b10010010,
		0b10010010,
		0b00000000,
		0b00000000,
	},
	// 0x6E 'n'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x6F 'o'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x70 'p'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01111100,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01111100,
		0b01000000,
		0b01000000,
	},
	// 0x71 'q'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111110,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000010,
		0b00000010,
	},
	// 0x72 'r'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01011100,
		0b01100010,
		0b01000000,
		0b01000000,
		0b01000000,
		0b01000000,
		0b00000000,
		0b00000000,
	},
	// 0x73 's'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00111100,
		0b01000000,
		0b00111100,
		0b00000010,
		0b01000010,
		0b00111100,
		0b00000000,
		0b00000000,
	},
	// 0x74 't'
	{
		0b00000000,
		0b00000000,
		0b00010000,
		0b00010000,
		0b01111100,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010010,
		0b00001100,
		0b00000000,
		0b00000000,
	},
	// 0x75 'u'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000110,
		0b00111010,
		0b00000000,
		0b00000000,
	},
	// 0x76 'v'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00100100,
		0b00100100,
		0b00011000,
		0b00000000,
		0b00000000,
	},
	// 0x77 'w'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b10000010,
		0b10000010,
		0b10010010,
		0b10010010,
		0b10101010,
		0b01000100,
		0b00000000,
		0b00000000,
	},
	// 0x78 'x'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01000010,
		0b00100100,
		0b00011000,
		0b00011000,
		0b00100100,
		0b01000010,
		0b00000000,
		0b00000000,
	},
	// 0x79 'y'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01000010,
		0b01000010,
		0b01000010,
		0b01000010,
		0b00111110,
		0b00000010,
		0b01000010,
		0b00111100,
	},
	// 0x7A 'z'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b01111110,
		0b00000100,
		0b00001000,
		0b00010000,
		0b00100000,
		0b01111110,
		0b00000000,
		0b00000000,
	},
	// 0x7B '{'
	{
		0b00000000,
		0b00001100,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00100000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00001100,
		0b00000000,
	},
	// 0x7C '|'
	{
		0b00000000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00010000,
		0b00000000,
	},
	// 0x7D '}'
	{
		0b00000000,
		0b00110000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00000100,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00001000,
		0b00110000,
		0b00000000,
	},
	// 0x7E '~'
	{
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00110010,
		0b01001100,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
		0b00000000,
	},
}

// Canvas wraps a native X11 BGRX framebuffer (4 bytes/pixel: B, G, R, X).
type Canvas struct {
	Pix []byte
	W   int
	H   int
}

// SetPixel writes an opaque RGB pixel into the BGRX buffer.
func (c *Canvas) SetPixel(x, y int, r, g, b uint8) {
	if x < 0 || y < 0 || x >= c.W || y >= c.H {
		return
	}
	i := (y*c.W + x) * 4
	c.Pix[i] = b
	c.Pix[i+1] = g
	c.Pix[i+2] = r
	c.Pix[i+3] = 0xFF
}

// GetPixelRGB reads the RGB values at (x, y), returning (0,0,0) if out of bounds.
func (c *Canvas) GetPixelRGB(x, y int) (r, g, b uint8) {
	if x < 0 || y < 0 || x >= c.W || y >= c.H {
		return 0, 0, 0
	}
	i := (y*c.W + x) * 4
	return c.Pix[i+2], c.Pix[i+1], c.Pix[i]
}

// BlendPixel alpha-blends an RGBA color onto the BGRX buffer.
func (c *Canvas) BlendPixel(x, y int, r, g, b, a uint8) {
	if a == 0 || x < 0 || y < 0 || x >= c.W || y >= c.H {
		return
	}
	i := (y*c.W + x) * 4
	if a == 255 {
		c.Pix[i] = b
		c.Pix[i+1] = g
		c.Pix[i+2] = r
		c.Pix[i+3] = 0xFF
		return
	}
	alpha := uint32(a)
	inv := uint32(255 - a)
	c.Pix[i] = uint8((uint32(b)*alpha + uint32(c.Pix[i])*inv + 127) / 255)
	c.Pix[i+1] = uint8((uint32(g)*alpha + uint32(c.Pix[i+1])*inv + 127) / 255)
	c.Pix[i+2] = uint8((uint32(r)*alpha + uint32(c.Pix[i+2])*inv + 127) / 255)
	c.Pix[i+3] = 0xFF
}

// FillRect fills an axis-aligned rectangle with a solid RGB color using fast row copies.
func (c *Canvas) FillRect(x, y, w, h int, r, g, b uint8) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > c.W {
		x1 = c.W
	}
	if y1 > c.H {
		y1 = c.H
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}

	rowLen := (x1 - x0) * 4
	firstStart := (y0*c.W + x0) * 4
	firstRow := c.Pix[firstStart : firstStart+rowLen]
	for p := 0; p < rowLen; p += 4 {
		firstRow[p] = b
		firstRow[p+1] = g
		firstRow[p+2] = r
		firstRow[p+3] = 0xFF
	}
	stride := c.W * 4
	dstOff := firstStart + stride
	for yy := y0 + 1; yy < y1; yy++ {
		copy(c.Pix[dstOff:dstOff+rowLen], firstRow)
		dstOff += stride
	}
}

// FillRectAlpha alpha-blends a solid RGBA rectangle onto the canvas.
func (c *Canvas) FillRectAlpha(x, y, w, h int, r, g, b, a uint8) {
	if a == 0 || w <= 0 || h <= 0 {
		return
	}
	if a == 255 {
		c.FillRect(x, y, w, h, r, g, b)
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > c.W {
		x1 = c.W
	}
	if y1 > c.H {
		y1 = c.H
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}

	alpha := uint32(a)
	inv := uint32(255 - a)
	sb := uint32(b) * alpha
	sg := uint32(g) * alpha
	sr := uint32(r) * alpha
	stride := c.W * 4
	rowBytes := (x1 - x0) * 4

	for yy := y0; yy < y1; yy++ {
		off := yy*stride + x0*4
		row := c.Pix[off : off+rowBytes]
		for p := 0; p < rowBytes; p += 4 {
			row[p] = uint8((sb + uint32(row[p])*inv + 127) / 255)
			row[p+1] = uint8((sg + uint32(row[p+1])*inv + 127) / 255)
			row[p+2] = uint8((sr + uint32(row[p+2])*inv + 127) / 255)
			row[p+3] = 0xFF
		}
	}
}

// FillRoundedRectAlpha draws a softly rounded rectangle with alpha blending.
func (c *Canvas) FillRoundedRectAlpha(x, y, w, h, radius int, r, g, b, a uint8) {
	if a == 0 || w <= 0 || h <= 0 {
		return
	}
	if radius <= 0 {
		c.FillRectAlpha(x, y, w, h, r, g, b, a)
		return
	}
	if radius*2 > w {
		radius = w / 2
	}
	if radius*2 > h {
		radius = h / 2
	}
	// Middle band without rounded corners.
	c.FillRectAlpha(x, y+radius, w, h-2*radius, r, g, b, a)
	// Top and bottom rounded bands row-by-row.
	rf := float64(radius)
	for dy := 0; dy < radius; dy++ {
		distY := rf - 0.5 - float64(dy)
		inset := int(math.Floor(rf - math.Sqrt(math.Max(0, rf*rf-distY*distY))))
		spanW := w - 2*inset
		if spanW > 0 {
			c.FillRectAlpha(x+inset, y+dy, spanW, 1, r, g, b, a)
			c.FillRectAlpha(x+inset, y+h-1-dy, spanW, 1, r, g, b, a)
		}
	}
}

// FillRoundedRect fills an opaque rounded rectangle.
func (c *Canvas) FillRoundedRect(x, y, w, h, radius int, r, g, b uint8) {
	c.FillRoundedRectAlpha(x, y, w, h, radius, r, g, b, 255)
}

// DrawRoundedBorder draws a crisp 1px rounded outline around a rectangle.
func (c *Canvas) DrawRoundedBorder(x, y, w, h, radius int, r, g, b uint8) {
	if w <= 1 || h <= 1 {
		return
	}
	if radius <= 0 {
		c.DrawBorder(x, y, w, h, 1, r, g, b)
		return
	}
	if radius*2 > w {
		radius = w / 2
	}
	if radius*2 > h {
		radius = h / 2
	}
	// Straight edges
	c.FillRect(x+radius, y, w-2*radius, 1, r, g, b)
	c.FillRect(x+radius, y+h-1, w-2*radius, 1, r, g, b)
	c.FillRect(x, y+radius, 1, h-2*radius, r, g, b)
	c.FillRect(x+w-1, y+radius, 1, h-2*radius, r, g, b)
	// Corner arcs
	rf := float64(radius)
	prevInset := radius
	for dy := 0; dy < radius; dy++ {
		distY := rf - 0.5 - float64(dy)
		inset := int(math.Floor(rf - math.Sqrt(math.Max(0, rf*rf-distY*distY))))
		endInset := prevInset
		if endInset < inset {
			endInset = inset
		}
		for px := inset; px <= endInset && px < radius; px++ {
			c.SetPixel(x+px, y+dy, r, g, b)
			c.SetPixel(x+w-1-px, y+dy, r, g, b)
			c.SetPixel(x+px, y+h-1-dy, r, g, b)
			c.SetPixel(x+w-1-px, y+h-1-dy, r, g, b)
		}
		prevInset = inset
	}
}

// DrawBorder draws a solid rectangular outline of the given thickness inside (x, y, w, h).
func (c *Canvas) DrawBorder(x, y, w, h, thickness int, r, g, b uint8) {
	if w <= 0 || h <= 0 || thickness <= 0 {
		return
	}
	if thickness*2 >= w || thickness*2 >= h {
		c.FillRect(x, y, w, h, r, g, b)
		return
	}
	c.FillRect(x, y, w, thickness, r, g, b)                                   // top
	c.FillRect(x, y+h-thickness, w, thickness, r, g, b)                       // bottom
	c.FillRect(x, y+thickness, thickness, h-2*thickness, r, g, b)             // left
	c.FillRect(x+w-thickness, y+thickness, thickness, h-2*thickness, r, g, b) // right
}

// DrawCircle draws a smooth filled circle centered at (cx, cy).
func (c *Canvas) DrawCircle(cx, cy, radius int, r, g, b uint8) {
	if radius <= 0 {
		c.SetPixel(cx, cy, r, g, b)
		return
	}
	rf := float64(radius)
	inner := rf - 0.5
	outer := rf + 0.5
	for dy := -radius - 1; dy <= radius+1; dy++ {
		py := cy + dy
		if py < 0 || py >= c.H {
			continue
		}
		dy2 := float64(dy * dy)
		for dx := -radius - 1; dx <= radius+1; dx++ {
			px := cx + dx
			if px < 0 || px >= c.W {
				continue
			}
			d := math.Sqrt(float64(dx*dx) + dy2)
			if d <= inner {
				c.SetPixel(px, py, r, g, b)
			} else if d < outer {
				a := uint8((outer - d) * 255.0)
				c.BlendPixel(px, py, r, g, b, a)
			}
		}
	}
}

// stampDisc draws an opaque fast integer disc used as a brush stamp for thick lines.
func (c *Canvas) stampDisc(cx, cy, radius int, r, g, b uint8) {
	if radius <= 0 {
		c.SetPixel(cx, cy, r, g, b)
		return
	}
	r2 := radius * radius
	for dy := -radius; dy <= radius; dy++ {
		py := cy + dy
		if py < 0 || py >= c.H {
			continue
		}
		dy2 := dy * dy
		for dx := -radius; dx <= radius; dx++ {
			if dx*dx+dy2 <= r2 {
				px := cx + dx
				if px >= 0 && px < c.W {
					i := (py*c.W + px) * 4
					c.Pix[i] = b
					c.Pix[i+1] = g
					c.Pix[i+2] = r
					c.Pix[i+3] = 0xFF
				}
			}
		}
	}
}

// DrawLine draws a line segment from (x0, y0) to (x1, y1) using Bresenham's algorithm
// with a circular brush of the given thickness.
func (c *Canvas) DrawLine(x0, y0, x1, y1, thickness int, r, g, b uint8) {
	if thickness < 1 {
		thickness = 1
	}
	rad := thickness / 2

	dx := x1 - x0
	if dx < 0 {
		dx = -dx
	}
	dy := y1 - y0
	if dy < 0 {
		dy = -dy
	}
	sx := 1
	if x0 > x1 {
		sx = -1
	}
	sy := 1
	if y0 > y1 {
		sy = -1
	}
	err := dx - dy

	for {
		if rad == 0 {
			c.SetPixel(x0, y0, r, g, b)
		} else {
			c.stampDisc(x0, y0, rad, r, g, b)
		}
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := 2 * err
		if e2 > -dy {
			err -= dy
			x0 += sx
		}
		if e2 < dx {
			err += dx
			y0 += sy
		}
	}
}

// fillTriangle rasterizes a filled triangle using exact half-space edge functions.
func (c *Canvas) fillTriangle(x0, y0, x1, y1, x2, y2 float64, r, g, b uint8) {
	minX := int(math.Floor(math.Min(x0, math.Min(x1, x2))))
	maxX := int(math.Ceil(math.Max(x0, math.Max(x1, x2))))
	minY := int(math.Floor(math.Min(y0, math.Min(y1, y2))))
	maxY := int(math.Ceil(math.Max(y0, math.Max(y1, y2))))

	if minX < 0 {
		minX = 0
	}
	if minY < 0 {
		minY = 0
	}
	if maxX >= c.W {
		maxX = c.W - 1
	}
	if maxY >= c.H {
		maxY = c.H - 1
	}
	if minX > maxX || minY > maxY {
		return
	}

	area := (x1-x0)*(y2-y0) - (y1-y0)*(x2-x0)
	if math.Abs(area) < 1e-6 {
		return
	}
	// Ensure consistent winding (area > 0)
	if area < 0 {
		x1, x2 = x2, x1
		y1, y2 = y2, y1
	}

	for y := minY; y <= maxY; y++ {
		py := float64(y) + 0.5
		for x := minX; x <= maxX; x++ {
			px := float64(x) + 0.5
			w0 := (x1-x0)*(py-y0) - (y1-y0)*(px-x0)
			if w0 < 0 {
				continue
			}
			w1 := (x2-x1)*(py-y1) - (y2-y1)*(px-x1)
			if w1 < 0 {
				continue
			}
			w2 := (x0-x2)*(py-y2) - (y0-y2)*(px-x2)
			if w2 < 0 {
				continue
			}
			i := (y*c.W + x) * 4
			c.Pix[i] = b
			c.Pix[i+1] = g
			c.Pix[i+2] = r
			c.Pix[i+3] = 0xFF
		}
	}
}

// DrawArrow draws a sleek arrow from (x0, y0) to (x1, y1) with a crisp filled arrowhead.
func (c *Canvas) DrawArrow(x0, y0, x1, y1, thickness int, r, g, b uint8) {
	if thickness < 1 {
		thickness = 1
	}
	dx := float64(x1 - x0)
	dy := float64(y1 - y0)
	length := math.Hypot(dx, dy)
	if length < 1.5 {
		c.stampDisc(x0, y0, maxInt(1, thickness/2), r, g, b)
		return
	}

	ux, uy := dx/length, dy/length
	px, py := -uy, ux // perpendicular unit vector

	headLen := math.Max(14.0, float64(thickness)*4.8)
	if headLen > length*0.65 {
		headLen = math.Max(6.0, length*0.65)
	}
	headHalfW := headLen * 0.44
	notchLen := headLen * 0.76

	// Stop the shaft cleanly inside the arrowhead notch so it never pokes through the tip.
	shaftEndX := float64(x1) - ux*notchLen
	shaftEndY := float64(y1) - uy*notchLen
	if length > notchLen {
		c.DrawLine(x0, y0, int(math.Round(shaftEndX)), int(math.Round(shaftEndY)), thickness, r, g, b)
	}

	tipX, tipY := float64(x1), float64(y1)
	baseX := tipX - ux*headLen
	baseY := tipY - uy*headLen
	leftX := baseX + px*headHalfW
	leftY := baseY + py*headHalfW
	rightX := baseX - px*headHalfW
	rightY := baseY - py*headHalfW

	// Render a crisp dart-style filled arrowhead as two triangles meeting at the notch.
	c.fillTriangle(tipX, tipY, leftX, leftY, shaftEndX, shaftEndY, r, g, b)
	c.fillTriangle(tipX, tipY, shaftEndX, shaftEndY, rightX, rightY, r, g, b)
}

// ApplyMosaic pixelates the given rectangle by averaging each blockSize x blockSize cell.
func (c *Canvas) ApplyMosaic(x, y, w, h, blockSize int) {
	if w < 0 {
		x += w
		w = -w
	}
	if h < 0 {
		y += h
		h = -h
	}
	if w <= 0 || h <= 0 {
		return
	}
	if blockSize < 2 {
		blockSize = 2
	}

	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > c.W {
		x1 = c.W
	}
	if y1 > c.H {
		y1 = c.H
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}

	stride := c.W * 4
	for by := y0; by < y1; by += blockSize {
		ey := by + blockSize
		if ey > y1 {
			ey = y1
		}
		for bx := x0; bx < x1; bx += blockSize {
			ex := bx + blockSize
			if ex > x1 {
				ex = x1
			}
			var sumB, sumG, sumR uint32
			count := uint32((ex - bx) * (ey - by))
			for yy := by; yy < ey; yy++ {
				off := yy*stride + bx*4
				end := yy*stride + ex*4
				for p := off; p < end; p += 4 {
					sumB += uint32(c.Pix[p])
					sumG += uint32(c.Pix[p+1])
					sumR += uint32(c.Pix[p+2])
				}
			}
			avgB := uint8(sumB / count)
			avgG := uint8(sumG / count)
			avgR := uint8(sumR / count)
			for yy := by; yy < ey; yy++ {
				off := yy*stride + bx*4
				end := yy*stride + ex*4
				for p := off; p < end; p += 4 {
					c.Pix[p] = avgB
					c.Pix[p+1] = avgG
					c.Pix[p+2] = avgR
					c.Pix[p+3] = 0xFF
				}
			}
		}
	}
}

// MeasureText returns the pixel width and height of s rendered at the given integer scale.
func MeasureText(s string, scale int) (w, h int) {
	if len(s) == 0 {
		return 0, 0
	}
	if scale < 1 {
		scale = 1
	}
	n := 0
	for range s {
		n++
	}
	return n * fontWidth * scale, fontHeight * scale
}

// MeasureText returns the pixel width and height of s rendered at the given integer scale.
func (c *Canvas) MeasureText(s string, scale int) (w, h int) {
	return MeasureText(s, scale)
}

// DrawText renders ASCII text onto the canvas at (x, y) using the embedded 8x12 bitmap font.
func (c *Canvas) DrawText(x, y int, s string, scale int, r, g, b uint8) {
	if len(s) == 0 {
		return
	}
	if scale < 1 {
		scale = 1
	}
	adv := fontWidth * scale
	stride := c.W * 4
	curX := x

	for _, ch := range s {
		if ch == ' ' {
			curX += adv
			continue
		}
		var idx int
		if ch >= 0x20 && ch <= 0x7E {
			idx = int(ch - 0x20)
		} else {
			idx = '?' - 0x20
		}
		glyph := &font8x12[idx]

		// Fast path for scale == 1 when glyph lies completely inside bounds.
		if scale == 1 && curX >= 0 && y >= 0 && curX+fontWidth <= c.W && y+fontHeight <= c.H {
			for row := 0; row < fontHeight; row++ {
				bits := glyph[row]
				if bits == 0 {
					continue
				}
				rowOff := (y+row)*stride + curX*4
				for col := 0; col < fontWidth; col++ {
					if bits&(0x80>>uint(col)) != 0 {
						p := rowOff + col*4
						c.Pix[p] = b
						c.Pix[p+1] = g
						c.Pix[p+2] = r
						c.Pix[p+3] = 0xFF
					}
				}
			}
			curX += adv
			continue
		}

		// General clipped/scaled path.
		for row := 0; row < fontHeight; row++ {
			bits := glyph[row]
			if bits == 0 {
				continue
			}
			py0 := y + row*scale
			for col := 0; col < fontWidth; col++ {
				if bits&(0x80>>uint(col)) == 0 {
					continue
				}
				px0 := curX + col*scale
				for sy := 0; sy < scale; sy++ {
					py := py0 + sy
					if py < 0 || py >= c.H {
						continue
					}
					for sx := 0; sx < scale; sx++ {
						px := px0 + sx
						if px < 0 || px >= c.W {
							continue
						}
						p := py*stride + px*4
						c.Pix[p] = b
						c.Pix[p+1] = g
						c.Pix[p+2] = r
						c.Pix[p+3] = 0xFF
					}
				}
			}
		}
		curX += adv
	}
}

// DrawTextShadow draws text with a subtle 1px dark drop shadow for readability over any background.
func (c *Canvas) DrawTextShadow(x, y int, s string, scale int, r, g, b uint8) {
	c.DrawText(x+1, y+1, s, scale, 10, 14, 24)
	c.DrawText(x, y, s, scale, r, g, b)
}

// CopyRect copies a rectangular block of BGRX pixels from src into the canvas using fast row copies.
func (c *Canvas) CopyRect(dstX, dstY int, src []byte, srcW, srcH, srcX, srcY, w, h int) {
	if w <= 0 || h <= 0 || srcW <= 0 || srcH <= 0 || c.W <= 0 || c.H <= 0 {
		return
	}
	if len(src) < srcW*srcH*4 || len(c.Pix) < c.W*c.H*4 {
		return
	}

	// Clip negative source/dest origins.
	if srcX < 0 {
		d := -srcX
		srcX = 0
		dstX += d
		w -= d
	}
	if srcY < 0 {
		d := -srcY
		srcY = 0
		dstY += d
		h -= d
	}
	if dstX < 0 {
		d := -dstX
		dstX = 0
		srcX += d
		w -= d
	}
	if dstY < 0 {
		d := -dstY
		dstY = 0
		srcY += d
		h -= d
	}

	// Clip right/bottom bounds against both source and destination.
	if srcX+w > srcW {
		w = srcW - srcX
	}
	if srcY+h > srcH {
		h = srcH - srcY
	}
	if dstX+w > c.W {
		w = c.W - dstX
	}
	if dstY+h > c.H {
		h = c.H - dstY
	}
	if w <= 0 || h <= 0 {
		return
	}

	rowBytes := w * 4
	srcStride := srcW * 4
	dstStride := c.W * 4
	srcOff := srcY*srcStride + srcX*4
	dstOff := dstY*dstStride + dstX*4

	for row := 0; row < h; row++ {
		copy(c.Pix[dstOff:dstOff+rowBytes], src[srcOff:srcOff+rowBytes])
		srcOff += srcStride
		dstOff += dstStride
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func absInt(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
