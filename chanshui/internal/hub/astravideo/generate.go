//go:build ignore

// Run with go generate in this directory. No external media or codecs are used.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
)

const (
	width  = 640
	height = 360
	rate   = 24000
)

func frame(pair string) []byte {
	img := image.NewGray(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Rect, image.NewUniform(color.Gray{20}), image.Point{}, draw.Src)
	// Seven segments, clockwise from the top, then the middle bar.
	for i, digit := range pair {
		x, w := 160+176*i, 144
		if pair[0] == '1' {
			x, w = 160+112*i, 24+184*i
		} else if pair[1] == '1' {
			x, w = 160+296*i, 208-184*i
		}
		bars := []image.Rectangle{
			image.Rect(x, 60, x+w, 84), image.Rect(x+w-24, 86, x+w, 166),
			image.Rect(x+w-24, 194, x+w, 274), image.Rect(x, 276, x+w, 300),
			image.Rect(x, 194, x+24, 274), image.Rect(x, 86, x+24, 166),
			image.Rect(x, 168, x+w, 192),
		}
		if digit == '1' {
			bars[1], bars[2] = image.Rect(x, 60, x+w, 178), image.Rect(x, 182, x+w, 300)
		}
		mask := [...]int{63, 6, 91, 79, 102, 109, 125, 7, 127, 111}[digit-'0']
		for j, r := range bars {
			if mask&(1<<j) != 0 {
				draw.Draw(img, r, image.White, image.Point{}, draw.Src)
			}
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 92}); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func tones(n int) []byte {
	const duration, fade = rate * 16 / 100, rate / 100
	pcm := make([]byte, rate*2*2)
	for i := range n {
		first := rate + (2*i-n+1)*duration - duration/2
		for j := range duration {
			gain := float64(min(j, duration-1-j, fade)) / fade
			y := math.Sin(2 * math.Pi * 880 * float64(j) / rate)
			binary.LittleEndian.PutUint16(pcm[2*(first+j):], uint16(int16(math.Round(24000*gain*y))))
		}
	}
	return pcm
}

func words(v ...uint32) []byte {
	var data []byte
	for _, x := range v {
		data = binary.LittleEndian.AppendUint32(data, x)
	}
	return data
}

// The RIFF chunk size excludes the header and word-alignment byte.
func chunk(tag string, parts ...[]byte) []byte {
	b := append([]byte(tag), 0, 0, 0, 0)
	for _, p := range parts {
		b = append(b, p...)
	}
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	if len(b)%2 != 0 {
		b = append(b, 0)
	}
	return b
}

func main() {
	const pcmBlock = 2 * rate
	header := chunk("LIST", []byte("hdrl"),
		chunk("avih", words(1000000, pcmBlock+width*height, 0, 0x110, 8, 0, 2, width*height, width, height, 0, 0, 0, 0)),
		chunk("LIST", []byte("strl"),
			chunk("strh", []byte("vidsMJPG"), words(0, 0, 0, 1, 1, 0, 8, width*height, 0xffffffff, 0, 0, width|height<<16)),
			chunk("strf", words(40, width, height, 1|24<<16), []byte("MJPG"), words(width*height*3, 0, 0, 0, 0))),
		chunk("LIST", []byte("strl"),
			chunk("strh", []byte("auds"), words(0, 0, 0, 0, 2, pcmBlock, 0, 8*rate, pcmBlock, 0xffffffff, 2, 0, 0)),
			chunk("strf", words(1|1<<16, rate, pcmBlock, 2|16<<16))))
	var index []map[string]any
	for i := range 4 {
		digits := []string{"38724619", "64278351"}[i/2]
		beeps := []string{"3142", "2413"}[i%2]
		movie := []byte("movi")
		var seek []byte
		blocks := [8][4]int{}
		add := func(tag string, data []byte) int {
			offset := 12 + len(header) + 8 + len(movie) + 8
			seek = append(seek, tag...)
			seek = append(seek, words(0x10, uint32(len(movie)), uint32(len(data)))...)
			movie = append(movie, chunk(tag, data)...)
			return offset
		}
		for card := range 4 {
			jpg := frame(digits[2*card : 2*card+2])
			pcm := tones(int(beeps[card] - '0'))
			for j := range 2 {
				blocks[card*2+j] = [4]int{add("00dc", jpg), len(jpg), add("01wb", pcm[j*pcmBlock:(j+1)*pcmBlock]), pcmBlock}
			}
		}
		avi := chunk("RIFF", []byte("AVI "), header, chunk("LIST", movie), chunk("idx1", seek))
		if err := os.WriteFile(fmt.Sprintf("media/%c.avi", 'A'+i), avi, 0644); err != nil {
			panic(err)
		}
		index = append(index, map[string]any{"digits": digits, "beeps": beeps, "sha256": fmt.Sprintf("%x", sha256.Sum256(avi)), "blocks": blocks})
	}
	data, err := json.Marshal(index)
	if err != nil {
		panic(err)
	}
	if err = os.WriteFile("media/index.json", append(data, '\n'), 0644); err != nil {
		panic(err)
	}
}
