package funnel

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"

	"golang.org/x/image/bmp"
)

// ICO embeds a DIB with doubled height (color bitmap plus transparency mask),
// without the BMP file header. Decode bounded, uncompressed Windows bitmaps.
func normalizeICOBitmap(data []byte) ([]byte, error) {
	if len(data) < 40 || binary.LittleEndian.Uint32(data[:4]) != 40 {
		return nil, fmt.Errorf("unsupported ICO bitmap header")
	}
	width := int(int32(binary.LittleEndian.Uint32(data[4:8])))
	height := int(int32(binary.LittleEndian.Uint32(data[8:12])))
	bits := int(binary.LittleEndian.Uint16(data[14:16]))
	if width < 128 || width > 2048 || height < 256 || height%2 != 0 || height > 4096 || binary.LittleEndian.Uint16(data[12:14]) != 1 || binary.LittleEndian.Uint32(data[16:20]) != 0 {
		return nil, fmt.Errorf("invalid ICO bitmap geometry")
	}
	height /= 2
	if bits != 1 && bits != 4 && bits != 8 && bits != 24 && bits != 32 {
		return nil, fmt.Errorf("unsupported ICO bitmap depth")
	}
	palette := 0
	if bits <= 8 {
		palette = int(binary.LittleEndian.Uint32(data[32:36]))
		if palette == 0 {
			palette = 1 << bits
		}
		if palette > 1<<bits {
			return nil, fmt.Errorf("invalid ICO palette")
		}
	}
	offset := 40 + palette*4
	stride := ((width*bits + 31) / 32) * 4
	pixelEnd := offset + stride*height
	maskStride := ((width + 31) / 32) * 4
	if pixelEnd > len(data) || (bits < 32 && pixelEnd+maskStride*height > len(data)) {
		return nil, fmt.Errorf("truncated ICO bitmap")
	}
	encoded := make([]byte, 14+pixelEnd)
	copy(encoded[:2], "BM")
	binary.LittleEndian.PutUint32(encoded[2:6], uint32(len(encoded)))
	binary.LittleEndian.PutUint32(encoded[10:14], uint32(14+offset))
	copy(encoded[14:], data[:pixelEnd])
	binary.LittleEndian.PutUint32(encoded[22:26], uint32(height))
	decoded, err := bmp.Decode(bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	hasAlpha := false
	if bits == 32 {
		for y := 0; y < height && !hasAlpha; y++ {
			for x := 0; x < width; x++ {
				if data[offset+y*stride+x*4+3] != 0 {
					hasAlpha = true
					break
				}
			}
		}
	}
	raster := image.NewNRGBA(image.Rect(0, 0, width, height))
	hasMask := pixelEnd+maskStride*height <= len(data)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			pixel := color.NRGBAModel.Convert(decoded.At(x, y)).(color.NRGBA)
			pixel.A = 255
			sourceY := height - 1 - y
			if hasAlpha {
				pixel.A = data[offset+sourceY*stride+x*4+3]
			}
			if hasMask && data[pixelEnd+sourceY*maskStride+x/8]&(0x80>>uint(x%8)) != 0 {
				pixel.A = 0
			}
			raster.SetNRGBA(x, y, pixel)
		}
	}
	var output bytes.Buffer
	if err := png.Encode(&output, raster); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}
