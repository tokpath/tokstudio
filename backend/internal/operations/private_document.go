package operations

import (
	"context"
	"time"
)

// Use the same private storage and encryption as merchant invoices. Object
// paths are constructed by the server after checking the owning record.
func (s *Service) StoreDocument(ctx context.Context, path string, data []byte) error {
	if s.InvoiceStore == nil || s.EncryptionKey == "" {
		return ErrNotReady
	}
	sealed, err := s.seal(data)
	if err != nil {
		return err
	}
	return s.InvoiceStore.Put(ctx, path, []byte(sealed), "application/octet-stream", time.Time{})
}
func (s *Service) ReadDocument(ctx context.Context, path, name, mime, digest string) ([]byte, error) {
	if s.InvoiceStore == nil || s.EncryptionKey == "" {
		return nil, ErrNotReady
	}
	sealed, err := s.InvoiceStore.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	file := InvoiceUpload{Filename: name, ContentType: mime}
	if err = s.open(string(sealed), &file.Data); err != nil {
		return nil, err
	}
	actual, err := ValidateDocument(&file)
	if err != nil || digest != actual {
		return nil, ErrConflict
	}
	return file.Data, nil
}
