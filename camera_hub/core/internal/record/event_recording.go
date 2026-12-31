package record

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/abema/go-mp4"
)

const longestPlaybackSegment = 65 * time.Minute

// FFmpeg writes a video track first. Read just the track headers; the movie's
// overall duration can include an audio tail and is zero for empty_moov.
func eventVideoDuration(f *os.File, size int64) time.Duration {
	var moov *mp4.BoxInfo
	hasData := false
	for i := 0; i < 16; i++ {
		b, err := mp4.ReadBoxInfo(f)
		if err != nil || b.Size < b.HeaderSize || b.Offset >= uint64(size) || b.Size > uint64(size)-b.Offset {
			return 0
		}
		if b.Type == mp4.BoxTypeMoov() {
			moov = b
		}
		if b.Type == mp4.BoxTypeMdat() && b.Size > b.HeaderSize {
			hasData = true
		}
		if moov != nil && hasData {
			break
		}
		if _, err := b.SeekToEnd(f); err != nil {
			return 0
		}
	}
	if moov == nil || !hasData {
		return 0
	}
	headers, err := mp4.ExtractBoxesWithPayload(f, moov, []mp4.BoxPath{
		{mp4.BoxTypeMvhd()},
		{mp4.BoxTypeTrak(), mp4.BoxTypeTkhd()},
		{mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMdhd()},
	})
	if err != nil {
		return 0
	}
	var scale uint32
	var video *mp4.Tkhd
	for _, h := range headers {
		switch b := h.Payload.(type) {
		case *mp4.Mvhd:
			scale = b.Timescale
		case *mp4.Tkhd:
			video = b
		case *mp4.Mdhd:
			if video == nil || video.Width == 0 || video.Height == 0 {
				continue
			}
			ticks := video.GetDuration()
			if ticks == 0 {
				scale = b.Timescale
				ticks = eventFragmentEnd(f, size, video.TrackID)
			}
			if scale == 0 || ticks > uint64(scale)*uint64(longestPlaybackSegment/time.Second) {
				return 0
			}
			return time.Duration(float64(ticks) * float64(time.Second) / float64(scale))
		}
	}
	return 0
}

// The final mfro points at the random-access index. Seek directly to the last
// video fragment, avoiding a scan of every GOP over a NAS. Missing or damaged
// indexes do not establish a reliable end time, so never guess from the plan.
func eventFragmentEnd(f *os.File, size int64, track uint32) uint64 {
	if size < 16 {
		return 0
	}
	tail, err := mp4.ExtractBoxWithPayload(io.NewSectionReader(f, size-16, 16), nil, mp4.BoxPath{mp4.BoxTypeMfro()})
	if err != nil || len(tail) != 1 {
		return 0
	}
	indexSize := int64(tail[0].Payload.(*mp4.Mfro).Size)
	if indexSize < 16 || indexSize >= size || indexSize > 4<<20 {
		return 0
	}
	index := size - indexSize
	tables, err := mp4.ExtractBoxWithPayload(io.NewSectionReader(f, index, indexSize), nil, mp4.BoxPath{mp4.BoxTypeMfra(), mp4.BoxTypeTfra()})
	if err != nil {
		return 0
	}
	for _, table := range tables {
		t := table.Payload.(*mp4.Tfra)
		if t.TrackID != track || len(t.Entries) == 0 {
			continue
		}
		off := t.GetMoofOffset(len(t.Entries) - 1)
		if off >= uint64(index) {
			return 0
		}
		part := io.NewSectionReader(f, int64(off), index-int64(off))
		box, err := mp4.ReadBoxInfo(part)
		if err != nil || box.Type != mp4.BoxTypeMoof() || box.Size > uint64(part.Size()) || box.Size > 4<<20 {
			return 0
		}
		if _, err = box.SeekToEnd(part); err != nil {
			return 0
		}
		data, err := mp4.ReadBoxInfo(part)
		if err != nil || data.Type != mp4.BoxTypeMdat() || data.Size <= data.HeaderSize || data.Size > uint64(part.Size())-box.Size {
			return 0
		}
		info, err := mp4.Probe(io.NewSectionReader(part, 0, int64(box.Size)))
		if err != nil {
			return 0
		}
		for _, segment := range info.Segments {
			if segment.TrackID == track && segment.Duration > 0 && segment.Size > 0 && uint64(segment.Size) <= data.Size-data.HeaderSize {
				end := segment.BaseMediaDecodeTime + uint64(segment.Duration)
				if end > segment.BaseMediaDecodeTime {
					return end
				}
			}
		}
	}
	return 0
}

// EventRecording resolves playback only on demand. Later FFmpeg segments share
// the first segment's filename timestamp, so use the previous seal as their start.
func (r *Recorder) EventRecording(id string, stamp time.Time) (string, time.Duration, bool) {
	dir := r.Config().Dir
	if dir == "" || stamp.IsZero() {
		return "", 0, false
	}
	root, err := deviceRoot(dir, id)
	if err != nil {
		return "", 0, false
	}
	defer root.Close()
	files, err := segments(root, id, nil)
	if err != nil {
		return "", 0, false
	}
	ends := make(map[string]time.Time, len(files))
	for _, f := range files {
		ends[f.Name] = f.ModifiedAt
	}
	var best string
	var latest time.Time
	for _, f := range files {
		if f.Size == 0 || f.ModifiedAt.Before(stamp) {
			continue
		}
		start, err := time.ParseInLocation("20060102_150405", f.Name[:15], time.Local)
		if err != nil || stamp.Before(start) {
			continue
		}
		sessionStart := start
		if len(f.Name) > 19 {
			const prefix = 15 + 1 + 12 + 1
			n, err := strconv.Atoi(f.Name[prefix : len(f.Name)-4])
			if err != nil {
				continue
			}
			if n > 0 {
				start = ends[fmt.Sprintf("%s%06d.mp4", f.Name[:prefix], n-1)]
			}
		}
		if start.IsZero() {
			if f.ModifiedAt.Sub(stamp) > longestPlaybackSegment {
				continue
			}
		} else if !start.After(latest) || stamp.Before(start) || stamp.Sub(start) > longestPlaybackSegment {
			continue
		}
		if r.IsWriting(dir, id, f.Name) {
			continue
		}
		// Check actual video duration only for plausible, closed candidates.
		file, err := OpenRecording(dir, id, f.Name)
		if err != nil {
			continue
		}
		duration := eventVideoDuration(file, f.Size)
		file.Close()
		if start.IsZero() {
			// Retention can remove the previous segment. Only later segments
			// are written directly; pre-roll exports keep their filename start.
			start = f.ModifiedAt.Add(-duration)
		}
		if duration <= 0 || start.Before(sessionStart) || !start.After(latest) || stamp.Before(start) || stamp.Sub(start) >= duration {
			continue
		}
		best, latest = f.Name, start
	}
	if best == "" {
		return "", 0, false
	}
	return best, stamp.Sub(latest), true
}
