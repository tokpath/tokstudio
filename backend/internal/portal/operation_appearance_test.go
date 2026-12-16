package portal

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/branding"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresOperationsBrandsDomainsAndContracts(t *testing.T) {
	f, p := setupOperations(t)
	ids := riskOperators(t, f)
	a, c := f.issueOps(t, ids[organization.OEM]), f.issueOps(t, ids[organization.Channel])
	var pngData bytes.Buffer
	opsCheck(t, png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 14, 14))))
	upload := uuid.NewString()
	logo := a.upload(t, "appearance.uploadLogo", gin.H{}, "logo.png", "image/png", pngData.Bytes(), 200, upload)
	if a.upload(t, "appearance.uploadLogo", gin.H{}, "logo.png", "image/png", pngData.Bytes(), 200, upload)["asset_id"] != logo["asset_id"] {
		t.Fatal("logo duplicated")
	}
	ref := gin.H{"asset_id": logo["asset_id"]}
	if !bytes.Equal(a.ok(t, "appearance.downloadLogo", ref)["bytes"].([]byte), pngData.Bytes()) {
		t.Fatal("logo corrupted")
	}
	p.call(t, "appearance.downloadLogo", ref, 404)
	c.call(t, "appearance.downloadLogo", ref, 404)
	first := a.ok(t, "appearance.get", nil)
	a.previewAndApply(t, "appearance.save", gin.H{"expected_version": first["version"], "values": gin.H{"primary_color": "#223344", "logo_url": logo["url"]}})
	c.ok(t, "appearance.save", gin.H{"expected_version": 0, "values": gin.H{"background_color": "#ffffff"}})
	theme := c.ok(t, "appearance.get", nil)
	if theme["effective"].(map[string]any)["primary_color"] != "#223344" || theme["inherited_from"].(map[string]any)["primary_color"] != "brand" {
		t.Fatal("inheritance")
	}
	c.ok(t, "appearance.save", gin.H{"expected_version": 1, "values": gin.H{}, "inherit": []string{"background_color"}})
	if p.ok(t, "appearance.get", nil)["effective"].(map[string]any)["logo_url"] == logo["url"] {
		t.Fatal("other brand changed")
	}
	var checked int
	f.a.DomainVerifier = branding.DomainVerifierFunc(func(context.Context, string, string) (branding.DomainVerification, error) {
		checked++
		return branding.DomainVerification{OwnershipVerified: true, TLSReady: true, RouteReady: true, ProviderReference: "isolated"}, nil
	})
	dns := a.previewAndApply(t, "domain.register", gin.H{"hostname": "portal.example.test"})
	id := dns["domain_id"]
	org, e := f.a.Organization.GetOperator(t.Context(), nil, a.space)
	opsCheck(t, e)
	change := gin.H{"domain_id": id, "expected_version": dns["version"], "brand_id": org.BrandID}
	p.call(t, "domain.enable", change, 409)
	a.call(t, "domain.enable", change, 403)
	tool := f.issueOps(t, a.space, "domain.list")
	if opsFind(t, tool.ok(t, "domain.list", nil), "id", id)["dns_records"] != nil {
		t.Fatal("read-only DNS secret")
	}
	key := uuid.NewString()
	verify := gin.H{"domain_id": id, "expected_version": dns["version"]}
	d := a.call(t, "domain.verify", verify, 200, key)
	a.call(t, "domain.verify", verify, 200, key)
	if checked != 1 {
		t.Fatal("multiple checks")
	}
	change["expected_version"] = d["version"]
	active := p.ok(t, "domain.enable", change)
	b, e := f.a.Branding.ResolveHost(t.Context(), nil, "portal.example.test")
	if e != nil || b.ID != org.BrandID {
		t.Fatal("domain not available", e)
	}
	change["expected_version"] = active["version"]
	p.ok(t, "domain.disable", change)
	if _, e = f.a.Branding.ResolveHost(t.Context(), nil, "portal.example.test"); e == nil {
		t.Fatal("still active")
	}
	data := []byte("%PDF-1.7\ncontract\n%%EOF")
	pdf := p.upload(t, "contract.upload", gin.H{}, "contract.pdf", "application/pdf", data, 200, key)
	if p.upload(t, "contract.upload", gin.H{}, "contract.pdf", "application/pdf", data, 200, key)["contract_id"] != pdf["contract_id"] {
		t.Fatal("contract duplicated")
	}
	file := gin.H{"contract_id": pdf["contract_id"]}
	c.call(t, "contract.download", file, 404)
	if !bytes.Equal(p.ok(t, "contract.download", file)["bytes"].([]byte), data) {
		t.Fatal("contract corrupted")
	}
	m := p.previewAndApply(t, "operator.create", gin.H{"kind": "channel", "name": "Contract buyer", "contract_attachment_id": pdf["contract_id"]})
	contract := opsFind(t, p.ok(t, "contract.list", nil), "id", pdf["contract_id"])
	if contract["buyer_ids"].([]any)[0] != m["buyer_id"] {
		t.Fatal("contract not attached")
	}
}
