package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDotEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	content := "# comentario\n\nST_A=uno\nexport ST_B=\"dos con espacios\"\nST_C='tres'\nST_KEEP=archivo\nST_EQ=a=b\nlinea_invalida\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ST_KEEP", "sistema")
	for _, k := range []string{"ST_A", "ST_B", "ST_C", "ST_EQ"} {
		os.Unsetenv(k)
		defer os.Unsetenv(k)
	}
	if err := LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"ST_A": "uno", "ST_B": "dos con espacios", "ST_C": "tres", "ST_KEEP": "sistema", "ST_EQ": "a=b"}
	for k, v := range want {
		if got := os.Getenv(k); got != v {
			t.Errorf("%s = %q, quería %q", k, got, v)
		}
	}
	if err := LoadDotEnv(filepath.Join(t.TempDir(), "no-existe")); err != nil {
		t.Errorf("archivo inexistente debía ignorarse: %v", err)
	}
}
