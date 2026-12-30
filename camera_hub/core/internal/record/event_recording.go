package record

import (
	"fmt"
	"strconv"
	"time"

	"github.com/abema/go-mp4"
)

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
		if err != nil {
			continue
		}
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
		if start.IsZero() || !start.After(latest) || stamp.Before(start) || stamp.Sub(start) > 65*time.Minute || r.IsWriting(dir, id, f.Name) {
			continue
		}
		// Pre-roll archives may be written much later than their actual end.
		// Prefer the movie duration when available, keeping fragmented MP4 support.
		file, err := OpenRecording(dir, id, f.Name)
		if err != nil {
			continue
		}
		headers, err := mp4.ExtractBoxesWithPayload(file, nil, []mp4.BoxPath{{mp4.BoxTypeMoov(), mp4.BoxTypeMvhd()}})
		file.Close()
		if err != nil || len(headers) != 1 {
			continue
		}
		if m, ok := headers[0].Payload.(*mp4.Mvhd); ok && m.Timescale > 0 && m.GetDuration() > 0 {
			seconds := float64(m.GetDuration()) / float64(m.Timescale)
			if stamp.Sub(start).Seconds() >= seconds {
				continue
			}
		}
		best, latest = f.Name, start
	}
	if best == "" {
		return "", 0, false
	}
	return best, stamp.Sub(latest), true
}
