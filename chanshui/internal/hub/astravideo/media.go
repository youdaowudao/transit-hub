package astravideo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"math/big"
	"runtime/metrics"
	"strconv"
	"strings"

	"golang.org/x/image/draw"
)

type frameOptions struct {
	FPS  float64
	Crop *struct {
		X, Y          *int
		Width, Height int
	}
	Size *struct{ Width, Height int }
}

type call struct {
	Type        string
	CallID      string  `json:"call_id"`
	VideoID     string  `json:"video_id"`
	FileID      *string `json:"file_id"`
	Execution   *string
	Status      string
	Compression *float64
	Start       *float64 `json:"start_seconds"`
	End         *float64 `json:"end_seconds"`
	Modalities  []string
	Frames      *frameOptions
	box         image.Rectangle
	w, h        int
	audio       bool
}

var errMemory = errors.New("所需内存超过本次任务可用内存")

func (c *call) validate() error {
	if c.Type == "video_metadata_call" {
		return nil
	}
	if c.Start == nil || c.End == nil || *c.Start < 0 || *c.Start >= min(*c.End, duration) {
		return errors.New("读取时间必须从片内开始，结束时间须晚于起点")
	}
	var frames bool
	for _, mode := range c.Modalities {
		switch mode {
		case "frames":
			frames = true
		case "audio":
			c.audio = true
		default:
			return errors.New("只能索取画面或声音")
		}
	}
	if len(c.Modalities) == 0 || (c.Frames != nil) != frames {
		return errors.New("读取内容为空，或画面选项与所要内容不符")
	}
	if c.audio && sample(min(*c.End, duration))-sample(*c.Start) < 300 {
		return errors.New("声音片段不足 300 个采样点，无法按要求回传")
	}
	if !frames {
		return nil
	}
	if c.Frames.FPS <= 0 {
		return errors.New("取帧频率必须是正数")
	}
	c.box = image.Rect(0, 0, width, height)
	if r := c.Frames.Crop; r != nil {
		if r.X == nil || r.Y == nil || *r.X < 0 || *r.Y < 0 || r.Width <= 0 || r.Height <= 0 || *r.X > width-r.Width || *r.Y > height-r.Height {
			return errors.New("画面裁剪范围为空或超出原图")
		}
		c.box = image.Rect(*r.X, *r.Y, *r.X+r.Width, *r.Y+r.Height)
	}
	c.w, c.h = c.box.Dx(), c.box.Dy()
	if s := c.Frames.Size; s != nil {
		if s.Width <= 0 || s.Height <= 0 {
			return errors.New("缩放后的宽高必须是正整数")
		}
		c.w, c.h = s.Width, s.Height
	}
	return nil
}

type frame struct {
	Timestamp float64 `json:"timestamp_seconds"`
	URL       string  `json:"image_url"`
}

type media struct {
	Frames []frame        `json:"frames,omitempty"`
	Audio  map[string]any `json:"audio,omitempty"`
}

// Keep space for the retained replay and for json.Marshal's growing buffer
// and returned copy. Variable media sizes are charged as they are produced.
type budget struct{ limit, replay int64 }

// Other questions run in the same process. Free and released heap pages
// can be reused, while the rest of the runtime's memory is still occupied.
func (b *budget) available() int64 {
	m := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	metrics.Read(m)
	used := m[0].Value.Uint64() - m[1].Value.Uint64() - m[2].Value.Uint64()
	return b.limit - max(b.replay, int64(used))
}

func (b *budget) reserve(n int) error {
	if int64(n) > b.limit/4-b.replay {
		return errMemory
	}
	b.replay += int64(n)
	return nil
}

func (b *budget) url(mime string, raw []byte) (string, error) {
	prefix := "data:" + mime + ";base64,"
	n := len(prefix) + base64.StdEncoding.EncodedLen(len(raw))
	if err := b.reserve(n + 96); err != nil {
		return "", err
	}
	var out strings.Builder
	out.Grow(n)
	out.WriteString(prefix)
	enc := base64.NewEncoder(base64.StdEncoding, &out)
	_, _ = enc.Write(raw)
	_ = enc.Close()
	return out.String(), nil
}

// Keep enough space for growth of the JPEG buffer and the base64 string
// while both the source and destination images may still be live.
type jpegBuffer struct {
	bytes.Buffer
	available int64
}

func (b *jpegBuffer) Write(p []byte) (int, error) {
	if int64(b.Len()+len(p)) > b.available/4 {
		return 0, errMemory
	}
	return b.Buffer.Write(p)
}

func (m *movie) imageURL(b *budget, c *call, second int) (string, error) {
	data := m.jpeg[second]
	if c.box == image.Rect(0, 0, width, height) && c.w == width && c.h == height {
		return b.url("image/jpeg", data)
	}
	// The source and resized image are grayscale. Check multiplication
	// before allocating, then enforce the JPEG format's own dimensions.
	free := b.available() - width*height
	if int64(c.w) > free/int64(c.h) {
		return "", errMemory
	}
	if c.w >= 1<<16 || c.h >= 1<<16 {
		return "", errors.New("缩放尺寸超出 JPEG 格式可编码的宽高")
	}
	src, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return "", errMissing
	}
	dst := image.NewGray(image.Rect(0, 0, c.w, c.h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, c.box, draw.Src, nil)
	encoded := jpegBuffer{available: free - int64(c.w)*int64(c.h)}
	if err := jpeg.Encode(&encoded, dst, &jpeg.Options{Quality: 80}); err != nil {
		if errors.Is(err, errMemory) {
			return "", err
		}
		return "", errors.New("裁剪后的画面无法编码为 JPEG")
	}
	return b.url("image/jpeg", encoded.Bytes())
}

// The first PCM sample at or after t. Compare the actual sample time to
// avoid rounding n/24000 up to n+1 after a floating-point multiplication.
func sample(t float64) int {
	i := int(t * rate)
	if float64(i)/rate < t {
		i++
	}
	return i
}

func (m *movie) wav(first, last int) []byte {
	n := 2 * (last - first)
	data := make([]byte, 44, 44+n)
	copy(data, "RIFF    WAVEfmt ")
	copy(data[36:], "data")
	for i, v := range [...]uint32{uint32(36 + n), 0, 0, 16, 1 | 1<<16, rate, 2 * rate, 2 | 16<<16, 0, uint32(n)} {
		if v != 0 {
			binary.LittleEndian.PutUint32(data[4+i*4:], v)
		}
	}
	for first < last {
		second := first / rate
		end := min((second+1)*rate, last)
		data = append(data, m.pcm[second][2*(first%rate):2*(end-second*rate)]...)
		first = end
	}
	return data
}

func decimal(x float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(x, 'g', -1, 64))
	return r
}

func (m *movie) read(ctx context.Context, b *budget, c *call, r *ReadRecord) (media, error) {
	var result media
	start, end := *c.Start, min(*c.End, duration)
	if c.Frames != nil {
		r.Crop = []int{c.box.Min.X, c.box.Min.Y, c.box.Dx(), c.box.Dy()}
		if (end-start)*c.Frames.FPS > float64(b.limit/4-b.replay)/96 {
			return result, errMemory
		}
		// Preserve the decimal interval exactly, including across frame
		// boundaries where repeated float addition can select the prior card.
		t, stop, step := decimal(start), decimal(end), new(big.Rat).Inv(decimal(c.Frames.FPS))
		last, second := -1.0, -1
		var url string
		for ; t.Cmp(stop) < 0; t.Add(t, step) {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			stamp, _ := t.Float64()
			if stamp <= last || stamp >= end {
				return result, errors.New("所要帧的时间点无法按递增顺序表示")
			}
			var err error
			if second != int(stamp) {
				second = int(stamp)
				url, err = m.imageURL(b, c, second)
			} else {
				err = b.reserve(len(url) + 96)
			}
			if err != nil {
				return result, err
			}
			result.Frames = append(result.Frames, frame{stamp, url})
			r.Frames = append(r.Frames, stamp)
			last = stamp
		}
	}
	if c.audio {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		first, last := sample(start), sample(end)
		length := 44 + 2*(last-first)
		if int64(length+base64.StdEncoding.EncodedLen(length)) > b.available() {
			return result, errMemory
		}
		url, err := b.url("audio/wav", m.wav(first, last))
		if err != nil {
			return result, err
		}
		result.Audio = map[string]any{"start_seconds": start, "audio_url": url}
		a, z := float64(first)/rate, float64(last)/rate
		r.AudioStart, r.AudioEnd = &a, &z
	}
	return result, nil
}
