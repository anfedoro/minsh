"""Serve only release assets on a temporary loopback TLS listener."""

import contextlib
import http.server
import threading

from tests.tls_pilot import local_certificate


@contextlib.contextmanager
def release_server(release, tmp_path, *, corrupt=None):
    cert_dir = tmp_path / "download-ca"
    cert_dir.mkdir(exist_ok=True)
    pem, context = local_certificate(cert_dir)

    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            prefix = "/releases/download/v1/"
            name = self.path.removeprefix(prefix)
            if not self.path.startswith(prefix) or name not in {
                "SHA256SUMS",
                "install-client.sh",
                "minsh-linux-amd64",
                "minsh-darwin-arm64",
            }:
                return self.send_error(404)
            data = (release / name).read_bytes()
            if name == corrupt:
                data = b"exit 0\n"
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

    with http.server.HTTPServer(("127.0.0.1", 0), Handler) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        worker = threading.Thread(
            target=server.serve_forever, args=(0.05,), daemon=True
        )
        worker.start()
        try:
            yield f"https://localhost:{server.server_port}/releases/download/v1", pem
        finally:
            server.shutdown()
            worker.join()
