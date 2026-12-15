package cli

import (
	"context"
	"io"
	"strings"
	"testing"

	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
)

type operationUserRepository struct{ app.Repository }

func (operationUserRepository) EnsureUser(context.Context, string) (domain.User, bool, error) {
	return domain.User{ID: "authenticated-alice"}, false, nil
}

type operationManagement struct {
	user, id string
	resets   int
}

func (m *operationManagement) ListLLMOperations(_ context.Context, user string) ([]domain.LLMOperation, error) {
	m.user = user
	return []domain.LLMOperation{{ID: strings.Repeat("a", 64), Stage: "summary", State: "unknown", Executions: 1}}, nil
}
func (m *operationManagement) RetryLLMOperation(_ context.Context, user, id string) error {
	m.user, m.id = user, id
	m.resets++
	return nil
}

func TestLLMCommandsRequireExplicitChargeAcceptanceAndAuthenticatedScope(t *testing.T) {
	management := &operationManagement{}
	service := app.NewService(operationUserRepository{}, nil, nil, nil)
	service.UseLLMOperations(management)
	var output strings.Builder
	r := Runner{Service: service, Out: &output, Err: io.Discard, DefaultUserID: "alice"}
	ctx := context.Background()
	id := strings.Repeat("a", 64)
	if err := r.Run(ctx, []string{"llm-operations"}); err != nil || !strings.Contains(output.String(), "unknown") || !strings.Contains(output.String(), id) {
		t.Fatalf("operation listing: %q, %v", output.String(), err)
	}
	for _, args := range [][]string{{"llm-retry", id}, {"llm-retry", id, "--force"}} {
		if err := r.Run(ctx, args); err == nil {
			t.Fatalf("accepted unconfirmed retry: %v", args)
		}
	}
	if management.resets != 0 {
		t.Fatal("retry ran without charge acceptance")
	}
	if err := r.Run(ctx, []string{"llm-retry", id, "--accept-possible-charge"}); err != nil {
		t.Fatal(err)
	}
	if management.resets != 1 || management.user != "authenticated-alice" || management.id != id {
		t.Fatalf("incorrect reset: %+v", management)
	}
	if err := r.Run(ctx, []string{"llm-retry", "invalid", "--accept-possible-charge"}); err == nil {
		t.Fatal("accepted invalid operation ID")
	}
	if management.resets != 1 {
		t.Fatal("invalid ID reached storage")
	}
}
