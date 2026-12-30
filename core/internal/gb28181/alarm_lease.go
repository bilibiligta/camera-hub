package gb28181

import "time"

func (s *Service) AlarmAcceptedAt(channel string) time.Time {
	if s.snapshotRunning() {
		if id, err := s.onlineChannel(channel); err == nil {
			return s.server.AlarmAcceptedAt(id)
		}
	}
	return time.Time{}
}
