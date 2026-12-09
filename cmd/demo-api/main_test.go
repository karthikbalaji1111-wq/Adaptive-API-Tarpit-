package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func get(t *testing.T, h http.Handler, path string, v any) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if v != nil && rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	return rec.Code
}

func TestCatalogSizeIsConfigurable(t *testing.T) {
	h := newHandler(1000)
	var page struct {
		Total int       `json:"total"`
		Items []product `json:"items"`
	}
	if code := get(t, h, "/api/products?page=50", &page); code != http.StatusOK {
		t.Fatalf("got %d", code)
	}
	if page.Total != 1000 || len(page.Items) != 20 || page.Items[0].ID != 981 {
		t.Fatalf("page 50 = total %d, %d items, first %d", page.Total, len(page.Items), page.Items[0].ID)
	}
	if code := get(t, h, "/api/products/1000", nil); code != http.StatusOK {
		t.Fatalf("last product: %d", code)
	}
	if code := get(t, h, "/api/products/1001", nil); code != http.StatusNotFound {
		t.Fatalf("past the end: %d", code)
	}
}

func TestProductByQuery(t *testing.T) {
	h := newHandler(100)
	var byPath, byQuery product
	get(t, h, "/api/products/42", &byPath)
	if code := get(t, h, "/api/product?id=42", &byQuery); code != http.StatusOK || byQuery != byPath {
		t.Fatalf("got %d %+v, want %+v", code, byQuery, byPath)
	}
	for _, path := range []string{"/api/product", "/api/product?id=x", "/api/product?id=101"} {
		if code := get(t, h, path, nil); code != http.StatusNotFound {
			t.Errorf("%s: %d", path, code)
		}
	}
}

func TestCatalogIsStable(t *testing.T) {
	a, b := catalog(50), catalog(50)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("product %d differs between builds", i+1)
		}
	}
	if catalog(10)[9] != a[9] {
		t.Fatal("a product changes with the catalog size")
	}
}
