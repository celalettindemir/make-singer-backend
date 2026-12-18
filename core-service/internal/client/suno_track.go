package client

import (
	"context"
	"errors"
	"net/url"
)

// ErrTrackMissing: the generation has no finished track with that audioId
// (Suno keeps files for 14 days).
var ErrTrackMissing = errors.New("suno: track not found")

// TrackReader reads one track of an earlier generation. It is separate from
// MusicGenerator so fakes of the generator keep compiling.
type TrackReader interface {
	TrackByID(ctx context.Context, taskID, audioID string) (*Track, error)
}

var _ TrackReader = (*SunoClient)(nil)

// TrackByID reads the generation once and returns the track with audioID.
// A generation that is not finished or lacks the track is ErrTrackMissing;
// transport and provider errors are returned as they are (nothing was spent,
// so the caller may retry).
func (c *SunoClient) TrackByID(ctx context.Context, taskID, audioID string) (*Track, error) {
	var data struct {
		Status   string `json:"status"`
		Response *struct {
			SunoData []struct {
				ID       string  `json:"id"`
				AudioURL string  `json:"audio_url"`
				Duration float64 `json:"duration"`
			} `json:"sunoData"`
		} `json:"response"`
	}
	if err := c.get(ctx, "/api/v1/generate/record-info?taskId="+url.QueryEscape(taskID), &data); err != nil {
		return nil, err
	}
	if data.Status != "SUCCESS" || data.Response == nil {
		return nil, ErrTrackMissing
	}
	for _, p := range data.Response.SunoData {
		if p.ID != "" && p.ID == audioID {
			return &Track{ID: p.ID, AudioURL: p.AudioURL, Duration: p.Duration}, nil
		}
	}
	return nil, ErrTrackMissing
}
