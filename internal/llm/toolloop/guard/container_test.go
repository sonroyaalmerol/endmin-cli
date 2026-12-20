package guard

import "testing"

func TestDetachedContainersAreFound(t *testing.T) {
	for command, want := range map[string]bool{
		"docker --context dev run -d postgres":                true,
		"docker compose -p demo -f compose.yaml up -d":        true,
		"docker compose up --wait":                            true,
		"docker compose start db":                             true,
		"docker compose run --rm -d web":                      true,
		"docker run -dp 8000:80 app":                          true,
		"docker run -eMODE=dev alpine":                        false,
		"docker run -p80:80 alpine -d":                        false,
		"docker run -d --name pg postgres:16":                 true,
		"docker run --rm -itd postgres":                       true,
		"docker run --name pg --detach postgres":              true,
		"podman container run -d redis":                       true,
		"cd db && docker compose up -d":                       true,
		"docker-compose up --detach":                          true,
		"docker start pg":                                     true,
		"/usr/bin/docker run -d nginx":                        true,
		"docker run --rm -e POSTGRES_PASSWORD=x postgres":     false,
		"docker run --rm -p 5432:5432 postgres postgres -d x": false,
		"docker run --rm -e d=1 alpine true":                  false,
		"docker start -a pg":                                  false,
		"docker compose up":                                   false,
		"docker compose down -v":                              false,
		"docker ps -a":                                        false,
		"docker run --detach=false --rm alpine":               false,
		"echo docker run -d":                                  false,
	} {
		if got := DetachesContainer(command); got != want {
			t.Errorf("%q: %v, want %v", command, got, want)
		}
	}
}
