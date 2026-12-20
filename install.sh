#!/bin/sh
set -eu

REPO="${ENDMIN_REPO:-sonroyaalmerol/endmin-cli}"
VERSION="${ENDMIN_VERSION:-latest}"
INSTALL_DIR="${ENDMIN_INSTALL_DIR:-${HOME}/.local/bin}"

say() {
	printf '%s\n' "$*"
}

err() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

need_cmd() {
	if ! command -v "$1" >/dev/null 2>&1; then
		err "required command not found: $1"
	fi
}

download() {
	url="$1"
	out="$2"
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 --output "$out" "$url"
	elif command -v wget >/dev/null 2>&1; then
		wget -qO "$out" "$url"
	else
		err "either curl or wget is required"
	fi
}

resolve_latest_version() {
	latest_url="https://github.com/${REPO}/releases/latest"
	if command -v curl >/dev/null 2>&1; then
		effective="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$latest_url")"
		tag="${effective##*/}"
		if [ -n "$tag" ] && [ "$tag" != "latest" ] && [ "$tag" != "releases" ]; then
			printf '%s\n' "$tag"
			return 0
		fi
	fi

	api_url="https://api.github.com/repos/${REPO}/releases/latest"
	tmp_json="$(mktemp)"
	download "$api_url" "$tmp_json"
	tag="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$tmp_json" | head -n 1)"
	rm -f "$tmp_json"
	if [ -z "$tag" ]; then
		err "failed to determine the latest release version for ${REPO}"
	fi
	printf '%s\n' "$tag"
}

detect_os() {
	case "$(uname -s)" in
		Linux) printf 'linux\n' ;;
		Darwin) printf 'darwin\n' ;;
		*) err "unsupported OS: $(uname -s)" ;;
	esac
}

detect_arch() {
	case "$(uname -m)" in
		x86_64|amd64) printf 'amd64\n' ;;
		aarch64|arm64) printf 'arm64\n' ;;
		*) err "unsupported architecture: $(uname -m)" ;;
	esac
}

verify_sha256() {
	file="$1"
	expected="$2"
	if command -v sha256sum >/dev/null 2>&1; then
		actual="$(sha256sum "$file" | awk '{print $1}')"
	elif command -v shasum >/dev/null 2>&1; then
		actual="$(shasum -a 256 "$file" | awk '{print $1}')"
	else
		say "warning: sha256sum/shasum not found; skipping checksum verification" >&2
		return 0
	fi
	if [ "$actual" != "$expected" ]; then
		err "checksum mismatch for $(basename "$file") (expected $expected, got $actual)"
	fi
}

main() {
	need_cmd tar
	need_cmd mktemp

	os="$(detect_os)"
	arch="$(detect_arch)"

	if [ "$VERSION" = "latest" ]; then
		VERSION="$(resolve_latest_version)"
	fi

	archive="endmin-${VERSION}-${os}-${arch}.tar.gz"
	base_url="https://github.com/${REPO}/releases/download/${VERSION}"

	tmpdir="$(mktemp -d)"
	trap 'rm -rf "$tmpdir"' EXIT INT TERM

	say "Downloading endmin ${VERSION} (${os}/${arch})..."
	download "${base_url}/${archive}" "${tmpdir}/${archive}"
	download "${base_url}/checksums.txt" "${tmpdir}/checksums.txt"

	expected="$(awk -v name="$archive" '{ f=$2; sub(/^\*/, "", f); if (f == name) { print $1; exit } }' "${tmpdir}/checksums.txt")"
	if [ -z "$expected" ]; then
		err "checksum for ${archive} not found in checksums.txt"
	fi
	verify_sha256 "${tmpdir}/${archive}" "$expected"

	tar -xzf "${tmpdir}/${archive}" -C "$tmpdir"
	src_dir="${tmpdir}/endmin-${VERSION}-${os}-${arch}"

	mkdir -p "$INSTALL_DIR"
	bin=endmin
	if [ ! -f "${src_dir}/${bin}" ]; then
		err "binary ${bin} not found in archive"
	fi
	tmp_bin="${INSTALL_DIR}/.${bin}.tmp.$$"
	cp "${src_dir}/${bin}" "$tmp_bin"
	chmod 755 "$tmp_bin"
	mv -f "$tmp_bin" "${INSTALL_DIR}/${bin}"
	# endmin-web became endmin daemon, which serves the web UI.
	rm -f "${INSTALL_DIR}/endmin-web"
	# endmin-cli became endmin.
	if [ -f "${INSTALL_DIR}/endmin-cli" ]; then
		"${INSTALL_DIR}/endmin-cli" daemon stop >/dev/null 2>&1 || true
		rm -f "${INSTALL_DIR}/endmin-cli"
		say "endmin-cli is now endmin. If you ran endmin-cli daemon install, run endmin daemon install again."
	fi
	# A daemon still running the old version stops; the next start runs this one.
	"${INSTALL_DIR}/${bin}" daemon stop >/dev/null 2>&1 || true

	say "Installed endmin (${VERSION}) to ${INSTALL_DIR}"

	case ":${PATH}:" in
		*":${INSTALL_DIR}:"*) ;;
		*)
			say ""
			say "Add ${INSTALL_DIR} to your PATH to run endmin:"
			say "  export PATH=\"${INSTALL_DIR}:\$PATH\""
			;;
	esac
}

main "$@"
