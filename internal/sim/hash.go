package sim

import "unicode/utf8"

const DefaultHashSeed uint32 = 2166136261
const hashPrime uint32 = 16777619

// WorldHashUTF16 folds code points, not code units. Lone surrogates are
// legitimate points in JS legacy saves; an explicit zero seed is legitimate too.
func WorldHashUTF16(u16 []uint16, seed uint32) uint32 {
	for i := 0; i < len(u16); i++ {
		point := uint32(u16[i])
		if point >= 0xd800 && point <= 0xdbff && i+1 < len(u16) && u16[i+1] >= 0xdc00 && u16[i+1] <= 0xdfff {
			point = 0x10000 + (point-0xd800)*1024 + uint32(u16[i+1]) - 0xdc00
			i++
		}
		seed = (seed ^ point) * hashPrime
	}
	return seed
}

// decodeWTF8 accepts UTF-8 and the surrogate byte sequences used by WTF-8.
func decodeWTF8(s string) (rune, int) {
	if len(s) >= 3 && s[0] == 0xed && s[1] >= 0xa0 && s[1] <= 0xbf && s[2]&0xc0 == 0x80 {
		return rune(s[0]&15)<<12 | rune(s[1]&63)<<6 | rune(s[2]&63), 3
	}
	return utf8.DecodeRuneInString(s)
}

// EncodeWTF16 converts a UTF-8/WTF-8 string into the original JS code units.
func EncodeWTF16(s string) []uint16 {
	units := make([]uint16, 0, len(s))
	for len(s) != 0 {
		r, n := decodeWTF8(s)
		s = s[n:]
		if r > 0xffff {
			r -= 0x10000
			units = append(units, uint16(0xd800+r>>10), uint16(0xdc00+r&1023))
		} else {
			units = append(units, uint16(r))
		}
	}
	return units
}

func HashString(s string) uint32 { return HashStringSeed(s, DefaultHashSeed) }

func HashStringSeed(s string, seed uint32) uint32 {
	for len(s) != 0 {
		r, n := decodeWTF8(s)
		s = s[n:]
		if r >= 0xd800 && r <= 0xdbff && len(s) != 0 {
			low, n := decodeWTF8(s)
			if low >= 0xdc00 && low <= 0xdfff {
				r = 0x10000 + (r-0xd800)*1024 + low - 0xdc00
				s = s[n:]
			}
		}
		seed = (seed ^ uint32(r)) * hashPrime
	}
	return seed
}
