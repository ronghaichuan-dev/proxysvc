package apple

import (
	"context"
	"testing"

	appleapi "proxy-svc/api/v1/apple"
	"proxy-svc/internal/adapter"
	"proxy-svc/internal/consts"
	"proxy-svc/internal/contract"
)

type aclTimezoneResolver struct {
	aclCalled    bool
	legacyCalled bool
	acl          []*adapter.AppleAdAccountOption
}

func (r *aclTimezoneResolver) ResolveOrganizationTimezone(context.Context, string, int) (string, error) {
	r.legacyCalled = true
	return "UTC", nil
}

func (r *aclTimezoneResolver) ResolveOrganizationTimezoneWithACL(_ context.Context, _ string, _ int, accounts []*adapter.AppleAdAccountOption) (string, error) {
	r.aclCalled = true
	r.acl = accounts
	return "Asia/Shanghai", nil
}

// TestDispatcherResolveTimezoneWithACL 验证信封中的 ACL 被反序列化并交给复用接口，
// 不再走会自行请求 /v1/acls 的旧接口。
func TestDispatcherResolveTimezoneWithACL(t *testing.T) {
	ctx := context.Background()
	store := &memCredentialStore{data: map[string]string{}}
	ref := &appleapi.AccountRef{Purpose: "apple_ads", AdAccountId: "123"}
	if err := store.Put(ctx, 7, ref, `{"org_id":"ORG1","private_key":"dummy"}`); err != nil {
		t.Fatal(err)
	}
	resolver := &aclTimezoneResolver{}
	d, err := NewDispatcher(7, &stubAdapter{}, nil, resolver, nil, store)
	if err != nil {
		t.Fatal(err)
	}
	aclRaw, err := contract.Marshal([]*adapter.AppleAdAccountOption{{Id: "123", OrgId: "ORG1", Timezone: "Asia/Shanghai"}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := contract.NewRequest(consts.MethodResolveOrganizationTZ, 7, ref, &appleapi.Payload{AdAccountACL: aclRaw}, "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := d.Handle(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Code != "" {
		t.Fatalf("unexpected response: %+v", res)
	}
	var tz string
	if err := contract.Unmarshal(res.Payload, &tz); err != nil {
		t.Fatal(err)
	}
	if tz != "Asia/Shanghai" || !resolver.aclCalled || resolver.legacyCalled || len(resolver.acl) != 1 || resolver.acl[0].Id != "123" {
		t.Fatalf("result=%q aclCalled=%v legacyCalled=%v acl=%+v", tz, resolver.aclCalled, resolver.legacyCalled, resolver.acl)
	}
}
