package mqtt

import "testing"

func TestEndpointReceiptEnvelope(t *testing.T) {
	for _, payload := range []string{
		`{"cmd":"endpoint_migration_v1","revision":7,"status":"applied"}`,
		`{"v":1,"t":0,"data":{"cmd":"endpoint_migration_v1","revision":7,"status":"applied"}}`,
	} {
		receipt, ok := DecodeEndpointReceipt("MB00001122334455", []byte(payload))
		if !ok || receipt.Revision != 7 || receipt.Status != "applied" {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
	}
	if _, ok := DecodeEndpointReceipt("MB00001122334455", []byte(`{"cmd":"endpoint_migration_v1","revision":7,"status":"sent"}`)); ok {
		t.Fatal("accepted unsupported receipt status")
	}
}
