package service

import (
	"context"

	"inv-api-server/internal/repository"
)

func (s *ModelService) SyncFactoryModel(ctx context.Context, input repository.FactoryModel) error {
	id, err := s.modelRepo.SyncFactoryModel(ctx, input)
	if err == nil {
		s.InvalidateModelCache(ctx, id)
	}
	return err
}
