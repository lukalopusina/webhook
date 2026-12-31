#!/usr/bin/env python3
"""Masks private values in result files, in place, so they can be published.

    mask.py <file> ...

Replaces merchant API keys (k6 saves them in its summary), the AWS account ID
and public IP addresses. Private addresses, such as 10.40.x.x, stay.
lib.sh runs it on the files of every run; logs saved by hand need it too.
"""
import ipaddress
import re
import sys

API_KEY = re.compile(rb"mk_[A-Za-z0-9_-]{30,}")
ACCOUNT = re.compile(rb"(?<!\d)\d{12}(?=\.dkr\.ecr\.)|(?<=:)\d{12}(?=:)|(?<=owner_id)(\W+)\d{12}(?!\d)")
IPV4 = re.compile(rb"(?<![\d.])(?:\d{1,3}\.){3}\d{1,3}(?!\.?\d)")
EC2_HOST = re.compile(rb"\bec2(?:-\d{1,3}){4}(?=\.)")


def mask_ip(match):
    try:
        public = ipaddress.ip_address(match.group().decode()).is_global
    except ValueError:
        return match.group()
    return b"x.x.x.x" if public else match.group()


def mask(data):
    data = API_KEY.sub(b"mk_REDACTED", data)
    data = ACCOUNT.sub(lambda m: (m.group(1) or b"") + b"000000000000", data)
    data = EC2_HOST.sub(b"ec2-x-x-x-x", data)
    return IPV4.sub(mask_ip, data)


def main():
    for path in sys.argv[1:]:
        with open(path, "rb") as f:
            data = f.read()
        masked = mask(data)
        if masked != data:
            with open(path, "wb") as f:
                f.write(masked)


if __name__ == "__main__":
    main()
