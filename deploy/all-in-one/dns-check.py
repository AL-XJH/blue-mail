#!/usr/bin/env python3
"""Bounded DNSSEC-validating DNS probe; no Python dependencies or shell parsing."""
import ipaddress
import os
import secrets
import socket
import struct
import sys
import time

LOCAL = "127.0.0.1:5353"
TCP_TIMEOUT = 1.25


def endpoint(value):
    if value.startswith("["):
        host, separator, port = value[1:].partition("]:")
    else:
        host, separator, port = value.rpartition(":")
    if not separator or not host or not port.isdecimal() or not 0 < int(port) < 65536:
        raise ValueError("expected a single numeric recursive DNS address:port")
    address = ipaddress.ip_address(host)
    return socket.AF_INET6 if address.version == 6 else socket.AF_INET, host, int(port)


def read_name(data, offset):
    """Return the end of a wire name and whether it denotes the root."""
    end = None
    size = 1  # terminating zero
    limit = len(data)
    while offset < limit:
        length = data[offset]
        if length == 0:
            return end or offset + 1, size == 1
        if length & 0xC0 == 0xC0 and offset + 1 < limit:
            # Pointers reference a prior suffix. Never follow a cycle or read
            # through the pointer that led to this suffix.
            end = end or offset + 2
            limit = offset
            offset = ((length & 0x3F) << 8) | data[offset + 1]
            if offset < 12:
                break
            continue
        if length > 63:
            break
        size += length + 1
        if size > 255:
            break
        offset += length + 1
    raise ValueError("invalid DNS name")


def check_records(data, offset, answers, authority, additional):
    found = False
    seen_opt = False
    for index in range(answers + authority + additional):
        offset, root = read_name(data, offset)
        if offset + 10 > len(data):
            raise ValueError("truncated DNS record")
        kind, cls, ttl, length = struct.unpack_from("!HHIH", data, offset)
        offset += 10
        end = offset + length
        if end > len(data):
            raise ValueError("truncated DNS record")
        if kind == 41:
            # EDNS can report an error even when the header RCODE is zero.
            if index < answers + authority or not root or seen_opt or ttl >> 24:
                raise ValueError("invalid or unsuccessful EDNS response")
            seen_opt = True
        elif index < answers and root and kind == 2 and cls == 1:
            name_end, empty = read_name(data, offset)
            if name_end != end or empty:
                raise ValueError("invalid root NS record")
            found = True
        offset = end
    if offset != len(data):
        raise ValueError("unexpected trailing DNS data")
    if not found:
        raise ValueError("missing root NS record")


def tcp_reply(family, address, packet):
    # The length prefix, payload and connection all share one deadline.
    deadline = time.monotonic() + TCP_TIMEOUT
    with socket.socket(family, socket.SOCK_STREAM) as sock:
        def set_remaining():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("DNS TCP response timed out")
            sock.settimeout(remaining)

        def read_exactly(size):
            result = bytearray()
            while len(result) < size:
                set_remaining()
                chunk = sock.recv(size - len(result))
                if not chunk:
                    raise ValueError("truncated DNS reply")
                result.extend(chunk)
            return result

        set_remaining()
        sock.connect(address)
        set_remaining()
        sock.sendall(struct.pack("!H", len(packet)) + packet)
        return read_exactly(struct.unpack("!H", read_exactly(2))[0])


def probe(value):
    family, host, port = endpoint(value)
    ident = secrets.randbelow(65536)
    # Root NS is independent of any third-party probe domain. DO requests DNSSEC;
    # Require recursion available (RA), authenticated data (AD) and a complete root NS answer.
    question = b"\0" + struct.pack("!HH", 2, 1)
    edns = b"\0" + struct.pack("!HHIH", 41, 1232, 0x8000, 0)
    packet = struct.pack("!6H", ident, 0x0100, 1, 0, 0, 1) + question + edns
    with socket.socket(family, socket.SOCK_DGRAM) as sock:
        sock.settimeout(1.25)
        sock.connect((host, port))
        sock.send(packet)
        data = sock.recv(16384)
    if len(data) >= 12 and data[:2] == packet[:2] and data[2] & 0x82 == 0x82:
        # QR and TC set for this transaction: retry the truncated query over TCP.
        data = tcp_reply(family, (host, port), packet)
    if len(data) < 12 + len(question):
        raise ValueError("truncated DNS reply")
    reply_id, flags, questions, answers, authority, additional = struct.unpack("!6H", data[:12])
    if (reply_id != ident or flags & 0xF800 != 0x8000 or flags & 0x0200
            or flags & 0x000F or flags & 0x00A0 != 0x00A0
            or questions != 1 or answers == 0 or data[12:12 + len(question)] != question):
        raise ValueError("recursive DNS returned no validated root NS answer")
    check_records(data, 12 + len(question), answers, authority, additional)


def main():
    configured = os.environ.get("BLUE_MAIL_RSPAMD_DNS", LOCAL).strip() or LOCAL
    # An override must not hide failure of the bundled resolver, or vice versa.
    for value in dict.fromkeys((LOCAL, configured)):
        try:
            probe(value)
        except (OSError, ValueError) as error:
            print(f"recursive DNS health failed for {value}: {error}", file=sys.stderr)
            return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
