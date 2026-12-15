package funnel

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestConnectionIconBitmapICOTransparencyAndBounds(t *testing.T) {
	const size = 128
	dib := make([]byte, 40+size*size*4+size/8*size)
	binary.LittleEndian.PutUint32(dib[:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], size)
	binary.LittleEndian.PutUint32(dib[8:12], size*2)
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 32)
	for pixel := 0; pixel < size*size; pixel++ {
		dib[40+pixel*4+2] = 200
	}
	// Transparent top-left pixel in the bottom-up AND mask.
	dib[40+size*size*4+(size-1)*size/8] = 0x80
	container := make([]byte, 22)
	binary.LittleEndian.PutUint16(container[2:4], 1)
	binary.LittleEndian.PutUint16(container[4:6], 1)
	binary.LittleEndian.PutUint32(container[14:18], uint32(len(dib)))
	binary.LittleEndian.PutUint32(container[18:22], 22)
	container = append(container, dib...)
	data, err := normalizeIcon(container)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, transparent := decoded.At(0, 0).RGBA()
	red, _, _, opaque := decoded.At(64, 64).RGBA()
	if transparent != 0 || opaque != 65535 || red == 0 {
		t.Fatal("ICO transparency or color lost")
	}
	for _, invalid := range [][]byte{dib[:50], append([]byte(nil), dib...)} {
		if len(invalid) > 50 {
			binary.LittleEndian.PutUint32(invalid[4:8], 0x7fffffff)
		}
		if _, err := normalizeICOBitmap(invalid); err == nil {
			t.Fatal("unbounded/truncated DIB accepted")
		}
	}
}
