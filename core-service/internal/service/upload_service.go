package service

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/model"
)

// FileUploader defines the interface for file upload operations
type FileUploader interface {
	UploadVocal(ctx context.Context, userID, projectID, sectionID, takeName string, file io.Reader, fileSize int64, mic model.MicInfo) (*model.UploadVocalResponse, error)
	DeleteVocal(ctx context.Context, userID, projectID, sectionID, takeID string) error
}

// UploadService handles file uploads to R2 storage
type UploadService struct {
	r2Client client.StorageClient
	r2Cfg    *config.R2Config
}

// NewUploadService creates a new upload service with R2 client
func NewUploadService(storage client.StorageClient, r2Cfg *config.R2Config) *UploadService {
	return &UploadService{
		r2Client: storage,
		r2Cfg:    r2Cfg,
	}
}

// UploadVocal uploads a vocal recording to R2 storage
func (s *UploadService) UploadVocal(ctx context.Context, userID, projectID, sectionID, takeName string, file io.Reader, fileSize int64, mic model.MicInfo) (*model.UploadVocalResponse, error) {
	takeID := uuid.New().String()

	// The key is prefixed with the user; client ids go through segment
	// validation. The mock path does the same validation.
	key, err := client.UserKey("vocals", userID, projectID, sectionID, takeID+".wav")
	if err != nil {
		return nil, err
	}

	// Use mock response if client is not configured
	if s.r2Client == nil {
		logVocalUpload(userID, projectID, sectionID, takeID, fileSize, mic)
		return s.uploadMock(takeID, key)
	}

	// Upload to R2. Upload also returns the URL; calling URLFor separately
	// would have meant a second (wasted) signing.
	var fileURL string
	var expiresAt time.Time
	if meta := micMetadata(mic); len(meta) > 0 {
		if mu, ok := s.r2Client.(client.MetadataUploader); ok {
			fileURL, expiresAt, err = mu.UploadWithMetadata(ctx, key, file, "audio/wav", meta)
		} else {
			fileURL, expiresAt, err = s.r2Client.Upload(ctx, key, file, "audio/wav")
		}
	} else {
		fileURL, expiresAt, err = s.r2Client.Upload(ctx, key, file, "audio/wav")
	}
	if err != nil {
		return nil, fmt.Errorf("could not upload the vocal: %w", err)
	}
	logVocalUpload(userID, projectID, sectionID, takeID, fileSize, mic)

	return &model.UploadVocalResponse{
		ID:         takeID,
		FileURL:    fileURL,
		Duration:   0, // Would need audio analysis to get actual duration
		SampleRate: 44100,
		Channels:   1,
		CreatedAt:  time.Now(),
		ExpiresAt:  model.ExpiresPtr(expiresAt),
	}, nil
}

// DeleteVocal deletes the vocal by its deterministic key. The key used to be
// the literal glob "vocals/*/<id>.wav", which matched no object.
func (s *UploadService) DeleteVocal(ctx context.Context, userID, projectID, sectionID, takeID string) error {
	key, err := client.UserKey("vocals", userID, projectID, sectionID, takeID+".wav")
	if err != nil {
		return err
	}
	if s.r2Client == nil {
		return nil // Mock: no-op
	}
	return s.r2Client.Delete(ctx, key)
}

// GetSignedURL generates a presigned URL for temporary access to a file
func (s *UploadService) GetSignedURL(ctx context.Context, key string, expiry time.Duration) (string, error) {
	if s.r2Client == nil {
		// Mock: the URL is produced with UnsignedURL so that KeyFromURL can
		// resolve it back to a key on a later request (e.g. in a master job).
		// The fixed cdn.makeasinger.com is an unknown host.
		return client.UnsignedURL(key, s.r2Cfg), nil
	}

	return s.r2Client.GetSignedURL(ctx, key, expiry)
}

// Mock implementation for development/testing
func (s *UploadService) uploadMock(takeID, key string) (*model.UploadVocalResponse, error) {
	return &model.UploadVocalResponse{
		ID: takeID,
		// UnsignedURL is used so that the mock output can also be resolved with
		// KeyFromURL (see the export/master/render mocks).
		FileURL:    client.UnsignedURL(key, s.r2Cfg),
		Duration:   32.5,
		SampleRate: 44100,
		Channels:   1,
		CreatedAt:  time.Now(),
	}, nil
}

// micMetadata builds the R2 object user metadata of R-VOC-17: `mic-kind` as is
// (a validated enum value) `mic-name` and `device-model` percent-encoded with
// url.PathEscape (UTF-8 bytes as %XX, spaces as %20), so it stays ASCII-safe
// for the x-amz-meta header. Only present values are included.
func micMetadata(mic model.MicInfo) map[string]string {
	meta := map[string]string{}
	if mic.Kind != "" {
		meta["mic-kind"] = mic.Kind
	}
	if mic.Name != "" {
		meta["mic-name"] = url.PathEscape(mic.Name)
	}
	if mic.DeviceModel != "" {
		meta["device-model"] = url.PathEscape(mic.DeviceModel)
	}
	return meta
}

// logVocalUpload writes one line per successful vocal upload. The file URL is
// deliberately absent: it is signed.
func logVocalUpload(userID, projectID, sectionID, takeID string, size int64, mic model.MicInfo) {
	log.Printf("vocal upload: user=%s project=%s section=%s take=%s size=%d micKind=%q micName=%q deviceModel=%q",
		userID, projectID, sectionID, takeID, size, mic.Kind, mic.Name, mic.DeviceModel)
}
