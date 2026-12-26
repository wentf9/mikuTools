package zproto

import "hash/crc32"

// crc16Poly is the CRC-16-CCITT (XMODEM) generator polynomial x^16 + x^12 + x^5 + 1.
const crc16Poly uint16 = 0x1021

// CRC16 computes the CRC-16-CCITT (XMODEM, poly 0x1021, init 0x0000) checksum
// matching GNU lrzsz 0.12.20's updcrc(..., 0) followed by two zero flush bytes.
func CRC16(data []byte) uint16 {
	return UpdateCRC16(0, data)
}

// UpdateCRC16 incrementally updates a CRC-16-CCITT (XMODEM) checksum with data.
func UpdateCRC16(crc uint16, data []byte) uint16 {
	for _, b := range data {
		crc = UpdateCRC16Byte(crc, b)
	}
	return crc
}

// UpdateCRC16Byte updates a CRC-16-CCITT (XMODEM) checksum with a single byte.
func UpdateCRC16Byte(crc uint16, b byte) uint16 {
	crc ^= uint16(b) << 8
	for range 8 {
		if crc&0x8000 != 0 {
			crc = (crc << 1) ^ crc16Poly
		} else {
			crc <<= 1
		}
	}
	return crc
}

// CRC32 computes the IEEE 802.3 CRC-32 (reflected polynomial 0xEDB88320,
// init 0xFFFFFFFF, final XOR 0xFFFFFFFF) matching GNU lrzsz 0.12.20's UPDC32.
func CRC32(data []byte) uint32 {
	return crc32.ChecksumIEEE(data)
}

// UpdateCRC32 incrementally updates an IEEE CRC-32 value (initial value 0) with data.
func UpdateCRC32(crc uint32, data []byte) uint32 {
	return crc32.Update(crc, crc32.IEEETable, data)
}
