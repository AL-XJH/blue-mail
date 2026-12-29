#!/usr/bin/env python3
"""Exercise real DNS packets, invalid responses and a missing resolver."""
import importlib.util
from pathlib import Path
import socket
import struct
import threading
import time
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("dns_check", Path(__file__).resolve().parents[1] / "dns-check.py")
assert spec is not None and spec.loader is not None
check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(check)


class DNSCheckTest(unittest.TestCase):
    def reply(self, flags=0x81A0, answers=1, wrong_id=False, records=None,
              authority=0, additional=0, tail=b""):
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.bind(("127.0.0.1", 0))
        sock.settimeout(3)
        address = f"127.0.0.1:{sock.getsockname()[1]}"

        def serve():
            try:
                data, peer = sock.recvfrom(4096)
                ident = struct.unpack("!H", data[:2])[0]
                if wrong_id:
                    ident ^= 1
                # Root NS -> a.root-servers.net; full RR, not just a header.
                name = b"\x01a\x0croot-servers\x03net\0"
                rr = b"\xc0\x0c" + struct.pack("!HHIH", 2, 1, 60, len(name)) + name
                payload = records if records is not None else (rr if answers else b"")
                header = struct.pack("!6H", ident, flags, 1, answers, authority, additional)
                sock.sendto(header + data[12:17] + payload + tail, peer)
            finally:
                sock.close()

        thread = threading.Thread(target=serve)
        thread.start()
        self.addCleanup(thread.join, 4)
        return address

    def test_validated_root_answer(self):
        check.probe(self.reply())

    def test_answer_count_requires_complete_root_ns_records(self):
        root = b"\xc0\x0c"
        header = struct.pack("!HHIH", 2, 1, 60, 3)
        for records in (b"", root, root + header + b"\x01a",
                        root + header + b"\x01a\x01",
                        b"\x01x\0" + header + b"\x01a\0",
                        root + struct.pack("!HHIH", 1, 1, 60, 4) + b"\x01\x02\x03\x04"):
            with self.subTest(records=records), self.assertRaises(ValueError):
                check.probe(self.reply(records=records))
        with self.assertRaises(ValueError):
            check.probe(self.reply(answers=2))

    def test_compressed_ns_names_and_additional_signatures(self):
        name = b"\x01a\x0croot-servers\x03net\0"
        first = b"\0" + struct.pack("!HHIH", 2, 1, 60, len(name)) + name
        second = b"\xc0\x0c" + struct.pack("!HHIH", 2, 1, 60, 4) + b"\x01b\xc0\x1e"
        signature = b"\0" + struct.pack("!HHIH", 46, 1, 60, 4) + b"data"
        check.probe(self.reply(answers=3, records=first + second + signature))

    def test_dns_error_rejected(self):
        with self.assertRaises(ValueError):
            check.probe(self.reply(flags=0x81A2))

    def test_complete_response_required_after_the_answer_section(self):
        glue = b"\xc0\x1d" + struct.pack("!HHIH", 1, 1, 60, 4) + b"\xc0\x00\x02\x01"
        opt = b"\0" + struct.pack("!HHIH", 41, 1232, 0x8000, 0)
        check.probe(self.reply(additional=2, tail=glue + opt))
        for kwargs in ({"authority": 1}, {"additional": 1, "tail": glue[:-1]},
                       {"additional": 2, "tail": glue + opt[:-1]}, {"tail": glue},
                       {"additional": 2, "tail": opt * 2}, {"authority": 1, "tail": opt}):
            with self.subTest(kwargs=kwargs), self.assertRaises(ValueError):
                check.probe(self.reply(**kwargs))

    def test_requires_recursion_and_checks_extended_error_code(self):
        with self.assertRaises(ValueError):
            check.probe(self.reply(flags=0x8120))
        # BADVERS has a zero low RCODE in the DNS header.
        opt = b"\0" + struct.pack("!HHIH", 41, 1232, 1 << 24, 0)
        with self.assertRaises(ValueError):
            check.probe(self.reply(additional=1, tail=opt))

    def test_unvalidated_answer_rejected(self):
        with self.assertRaises(ValueError):
            check.probe(self.reply(flags=0x8180))

    def test_empty_answer_rejected(self):
        with self.assertRaises(ValueError):
            check.probe(self.reply(answers=0))

    def test_wrong_transaction_rejected(self):
        with self.assertRaises(ValueError):
            check.probe(self.reply(wrong_id=True))

    def tcp_fallback(self, slow=False):
        tcp = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        tcp.bind(("127.0.0.1", 0))
        tcp.listen(1)
        tcp.settimeout(2)
        udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        udp.bind(tcp.getsockname())
        udp.settimeout(2)
        address = f"127.0.0.1:{tcp.getsockname()[1]}"

        def serve():
            with udp, tcp:
                packet, peer = udp.recvfrom(512)
                udp.sendto(packet[:2] + struct.pack("!5H", 0x8380, 1, 0, 0, 0) + packet[12:17], peer)
                conn, _ = tcp.accept()
                with conn:
                    conn.settimeout(2)
                    conn.recv(len(packet) + 2, socket.MSG_WAITALL)
                    record = b"\0" + struct.pack("!HHIH", 2, 1, 60, 3) + b"\x01a\0"
                    payload = packet[:2] + struct.pack("!5H", 0x81A0, 1, 1, 0, 0) + packet[12:17] + record
                    frame = struct.pack("!H", len(payload)) + payload
                    for part in (frame[:1], frame[1:3], frame[3:10], frame[10:]):
                        try:
                            conn.sendall(part)
                        except (BrokenPipeError, ConnectionResetError):
                            return
                        if slow:
                            time.sleep(0.1)

        thread = threading.Thread(target=serve)
        thread.start()
        self.addCleanup(thread.join, 3)
        return address

    def test_tcp_fallback_reads_fragmented_frames(self):
        check.probe(self.tcp_fallback())

    def test_tcp_fragments_do_not_restart_timeout(self):
        with patch.object(check, "TCP_TIMEOUT", 0.2), self.assertRaises(TimeoutError):
            check.probe(self.tcp_fallback(slow=True))

    def test_dead_resolver_rejected(self):
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.bind(("127.0.0.1", 0))
        address = f"127.0.0.1:{sock.getsockname()[1]}"
        sock.close()
        with self.assertRaises(OSError):
            check.probe(address)


if __name__ == "__main__":
    unittest.main()
