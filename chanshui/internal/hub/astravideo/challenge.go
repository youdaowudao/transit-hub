// Package astravideo serves local video tool calls for one frozen question.
package astravideo

import (
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	width    = 640
	height   = 360
	rate     = 24000
	duration = 8
)

type Challenge struct {
	Clip, SHA256, Prompt, Expected string
}

type recipe struct {
	Digits, Beeps, SHA256 string
	Blocks                [duration][4]int // JPEG offset and length, PCM offset and length
}

type movie struct {
	jpeg, pcm [duration][]byte
}

//go:generate go run generate.go
//go:embed media/*.avi media/index.json
var files embed.FS

var index = func() (items [4]recipe) {
	data, _ := files.ReadFile("media/index.json")
	if json.Unmarshal(data, &items) != nil {
		return [4]recipe{}
	}
	return items
}()

// Exclude both playback orders, so visual order alone never gives the answer.
var orders = strings.Fields("1234 1243 1324 1342 1423 1432 2134 2143 2314 2341 2431 3124 3214 3241 3412 3421 4123 4132 4213 4231 4312 4321")

func Generate(seed int64) Challenge {
	if seed < 0 {
		return Challenge{}
	}
	i := seed % 4
	r := index[i]
	order := orders[seed/4%int64(len(orders))]
	var groups []string
	for _, tone := range order {
		at := strings.IndexRune(r.Beeps, tone) * 2
		if at < 0 || len(r.Digits) != 8 || len(r.Beeps) != 4 || len(r.SHA256) != 64 {
			return Challenge{}
		}
		groups = append(groups, r.Digits[at:at+2])
	}
	prompt := "请用视频读取工具查看这段 8 秒短片的画面和原声。建议一次读取全片，每秒 1 帧，保留声音。每张数字卡显示 2 秒。四张卡的短音次数各不相同，1、2、3、4 声各出现一次。请按响 " + strings.Join(strings.Split(order, ""), "、") + " 声的顺序，写出各自对应的两位数。只输出四组两位数，用空格分隔。"
	return Challenge{string('A' + rune(i)), r.SHA256, prompt, strings.Join(groups, " ")}
}

var errMissing = errors.New("原短片缺失或版本不符，未发送视频。请恢复原版本后补测或新建报告。")

func openMovie(ch Challenge) (*movie, error) {
	if len(ch.Clip) != 1 || ch.Clip[0] < 'A' || ch.Clip[0] > 'D' {
		return nil, errMissing
	}
	i := int(ch.Clip[0] - 'A')
	for j := range orders {
		if Generate(int64(j*4+i)) == ch {
			data, err := files.ReadFile("media/" + ch.Clip + ".avi")
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != ch.SHA256 {
				return nil, errMissing
			}
			return splitMovie(data, index[i])
		}
	}
	return nil, errMissing
}

func splitMovie(data []byte, spec recipe) (*movie, error) {
	m := new(movie)
	var last int
	for i, b := range spec.Blocks {
		for j, tag := range []string{"00dc", "01wb"} {
			at, size := b[j*2], b[j*2+1]
			if at < 8 || at > len(data) || size <= 0 || size > len(data)-at || (last != 0 && at != last+8) ||
				string(data[at-8:at-4]) != tag || int(binary.LittleEndian.Uint32(data[at-4:])) != size {
				return nil, errMissing
			}
			last = at + size + size%2
		}
		if b[3] != rate*2 {
			return nil, errMissing
		}
		m.jpeg[i] = data[b[0] : b[0]+b[1]]
		m.pcm[i] = data[b[2] : b[2]+b[3]]
	}
	return m, nil
}
