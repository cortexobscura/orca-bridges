package kallisti

import "testing"

func TestCheckServerRefusesAnEmptyQueryOrFragment(t *testing.T) {
	for _, server := range []string{
		"https://chat.example.org?", "https://chat.example.org#", "https://chat.example.org/?",
		"https://chat.example.org/#", "https://chat.example.org?#", "https://chat.example.org#x",
		"http://127.0.0.1:9?", "http://127.0.0.1:9#",
	} {
		if err := CheckServer(server); err == nil {
			t.Errorf("%q: accepted", server)
		}
	}
}
