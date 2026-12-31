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
				ticks = eventFragmentEnd(f, size, video.TrackID, int64(moov.Offset+moov.Size))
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
// video fragment, avoiding a scan of every GOP over a NAS.
func eventFragmentEnd(f *os.File, size int64, track uint32, first int64) uint64 {
	if size < 16 {
		return 0
	}
	tail, err := mp4.ExtractBoxWithPayload(io.NewSectionReader(f, size-16, 16), nil, mp4.BoxPath{mp4.BoxTypeMfro()})
	if err != nil || len(tail) != 1 {
		return unindexedFragmentEnd(f, first, size, track)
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
		frag, ok := readEventFragment(f, int64(off), index)
		if !ok {
			return 0
		}
		end, _ := frag.videoEnd(track)
		return end
	}
	return 0
}

// FFmpeg can omit the optional mfra trailer. Only accept complete pairs up
// to the exact EOF. Skip the mdat payload and never ignore a damaged trailer.
func unindexedFragmentEnd(f *os.File, first, size int64, track uint32) uint64 {
	var prev eventFragment
	for range 4096 {
		frag, ok := readEventFragment(f, first, size)
		if !ok {
			return 0
		}
		first = frag.next
		if first == size {
			end, valid := frag.videoEnd(track)
			if valid && end == 0 && prev.moof != nil {
				// AAC may have a final audio-only fragment after the last video GOP.
				end, _ = prev.videoEnd(track)
			}
			return end
		}
		prev = frag
	}
	return 0
}

type eventFragment struct {
	moof    *io.SectionReader
	payload uint64
	next    int64
}

func readEventFragment(f *os.File, off, limit int64) (eventFragment, bool) {
	part := io.NewSectionReader(f, off, limit-off)
	box, err := mp4.ReadBoxInfo(part)
	if err != nil || box.Type != mp4.BoxTypeMoof() || box.Size <= box.HeaderSize || box.Size > 4<<20 || box.Size > uint64(part.Size()) {
		return eventFragment{}, false
	}
	if _, err = box.SeekToEnd(part); err != nil {
		return eventFragment{}, false
	}
	data, err := mp4.ReadBoxInfo(part)
	if err != nil || data.Type != mp4.BoxTypeMdat() || data.ExtendToEOF || data.Size <= data.HeaderSize || data.Size > uint64(part.Size())-box.Size {
		return eventFragment{}, false
	}
	return eventFragment{moof: io.NewSectionReader(f, off, int64(box.Size)), payload: data.Size - data.HeaderSize, next: off + int64(box.Size+data.Size)}, true
}

func (frag eventFragment) videoEnd(track uint32) (uint64, bool) {
	info, err := mp4.Probe(frag.moof)
	if err != nil || len(info.Segments) == 0 {
		return 0, false
	}
	var end uint64
	for _, seg := range info.Segments {
		if seg.Duration == 0 || seg.Size == 0 || uint64(seg.Size) > frag.payload {
			return 0, false
		}
		frag.payload -= uint64(seg.Size)
		if seg.TrackID == track {
			end = seg.BaseMediaDecodeTime + uint64(seg.Duration)
			if end <= seg.BaseMediaDecodeTime {
				return 0, false
			}
		}
	}
	return end, true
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
