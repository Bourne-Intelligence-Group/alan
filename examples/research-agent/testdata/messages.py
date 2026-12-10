"""A loopback Claude Messages fixture for the research agent.

It answers by turn, which it reads from the transcript length in the request,
so it proposes the same tool for the same turn however often it is asked.
It never sees the store.
"""

import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

SCRIPT = [
    {"tool": "search", "query": "reading room reopens", "document": "", "body": "", "text": ""},
    {"tool": "read", "query": "", "document": "access", "body": "", "text": ""},
    {"tool": "note", "query": "", "document": "", "body": "Reopens Mon 4 Jan 2027 at 9:00. Main-entrance ramp open since 15 Dec.", "text": ""},
    {"tool": "finish", "query": "", "document": "", "body": "",
     "text": "The reading room reopens on Monday 4 January 2027 at 9:00. The main-entrance wheelchair ramp has been open since 15 December 2026. A note was saved for the front desk."},
]


class Fixture(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        sys.stderr.write("fixture: " + (fmt % args) + "\n")

    def do_POST(self):
        if self.path != "/v1/messages":
            self.send_error(404)
            return
        try:
            length = int(self.headers["Content-Length"])
            if not 0 < length <= 262144:
                raise ValueError("invalid length")
            request = json.loads(self.rfile.read(length))
            user = json.loads(request["messages"][0]["content"])
            turn = len(user["transcript"]) // 2
            proposal = SCRIPT[min(turn, len(SCRIPT) - 1)]
        except (KeyError, IndexError, ValueError, TypeError):
            self.send_error(400, "unsupported fixture request")
            return
        print(f"fixture: turn {turn} -> {proposal['tool']}", flush=True)
        body = json.dumps({
            "id": f"fixture-turn-{turn}",
            "type": "message",
            "role": "assistant",
            "model": "controlled-fixture",
            "content": [{"type": "text", "text": json.dumps(proposal)}],
            "stop_reason": "end_turn",
            "stop_sequence": None,
            "usage": {"input_tokens": 40, "output_tokens": 20},
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 18484
    with ThreadingHTTPServer(("127.0.0.1", port), Fixture) as server:
        print(f"fixture listening on http://127.0.0.1:{port}/v1/messages", flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass
