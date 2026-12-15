package app

import (
	"context"
	"encoding/hex"
	"fmt"

	"smart-assistent/internal/domain"
)

func (s *Service) UseLLMOperations(operations LLMOperationManagement) { s.llmOperations = operations }

func (s *Service) LLMOperations(ctx context.Context, externalUserID string) ([]domain.LLMOperation, error) {
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return nil, err
	}
	if s.llmOperations == nil {
		return nil, fmt.Errorf("LLM operation storage is not configured")
	}
	return s.llmOperations.ListLLMOperations(ctx, user.ID)
}

func (s *Service) RetryLLMOperation(ctx context.Context, externalUserID, id string) error {
	if data, err := hex.DecodeString(id); err != nil || len(data) != 32 {
		return ErrInvalidLLMOperationID
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return err
	}
	if s.llmOperations == nil {
		return fmt.Errorf("LLM operation storage is not configured")
	}
	if err := s.llmOperations.RetryLLMOperation(ctx, user.ID, id); err != nil {
		return err
	}
	if s.logger != nil {
		s.logger.Warn("LLM operation retry explicitly authorized", "user_id", user.ID, "operation_id", id, "duplicate_charge_possible", true)
	}
	return nil
}
