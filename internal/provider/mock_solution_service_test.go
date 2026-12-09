package provider

import (
	"context"

	megaport "github.com/megaport/megaportgo"
)

// MockSolutionService is a mock of the Solution Service for testing.
type MockSolutionService struct {
	BuyDCIResult                   *megaport.BuyDCIResponse
	BuyDCIErr                      error
	CapturedBuyDCIRequest          *megaport.BuyDCIRequest
	GetSolutionResult              *megaport.Solution
	GetSolutionErr                 error
	GetSolutionBillableResult      *megaport.SolutionBillable
	GetSolutionBillableErr         error
	UpdateSolutionErr              error
	CapturedUpdateSolutionRequests []*megaport.UpdateSolutionRequest
	CancelSolutionErr              error
	CapturedCancelSolutionRequests []*megaport.CancelSolutionRequest
	ListSolutionsResult            []*megaport.SolutionSummary
	ListSolutionsErr               error
	CancellationChargesResult      *megaport.SolutionCancellationCharges
	CancellationChargesErr         error
	LockSolutionErr                error
	UnlockSolutionErr              error
}

var _ megaport.SolutionService = &MockSolutionService{}

// BuyDCI returns the result with the error, as the SDK does when the DCI is ordered but not ready in time.
func (m *MockSolutionService) BuyDCI(_ context.Context, req *megaport.BuyDCIRequest) (*megaport.BuyDCIResponse, error) {
	m.CapturedBuyDCIRequest = req
	return m.BuyDCIResult, m.BuyDCIErr
}

func (m *MockSolutionService) GetSolution(_ context.Context, _ string) (*megaport.Solution, error) {
	if m.GetSolutionErr != nil {
		return nil, m.GetSolutionErr
	}
	return m.GetSolutionResult, nil
}

func (m *MockSolutionService) GetSolutionBillable(_ context.Context, _ string) (*megaport.SolutionBillable, error) {
	if m.GetSolutionBillableErr != nil {
		return nil, m.GetSolutionBillableErr
	}
	return m.GetSolutionBillableResult, nil
}

func (m *MockSolutionService) UpdateSolution(_ context.Context, req *megaport.UpdateSolutionRequest) error {
	m.CapturedUpdateSolutionRequests = append(m.CapturedUpdateSolutionRequests, req)
	return m.UpdateSolutionErr
}

func (m *MockSolutionService) CancelSolution(_ context.Context, req *megaport.CancelSolutionRequest) error {
	m.CapturedCancelSolutionRequests = append(m.CapturedCancelSolutionRequests, req)
	return m.CancelSolutionErr
}

func (m *MockSolutionService) ListSolutions(_ context.Context, _ *megaport.ListSolutionsRequest) ([]*megaport.SolutionSummary, error) {
	return m.ListSolutionsResult, m.ListSolutionsErr
}

func (m *MockSolutionService) GetSolutionCancellationCharges(_ context.Context, _ string) (*megaport.SolutionCancellationCharges, error) {
	return m.CancellationChargesResult, m.CancellationChargesErr
}

func (m *MockSolutionService) LockSolution(_ context.Context, _ string) error {
	return m.LockSolutionErr
}

func (m *MockSolutionService) UnlockSolution(_ context.Context, _ string) error {
	return m.UnlockSolutionErr
}
