"""Run inside an ordinary client Pod; never print response bodies or addresses."""

from http.client import HTTPConnection
from ipaddress import ip_address
import sys


def probe(ip, http, admin):
    host = str(ip_address(ip))
    public = HTTPConnection(host, int(http), timeout=3)
    public.request("GET", "/", headers={"Host": "unknown.invalid"})
    status = public.getresponse().status
    public.close()

    for _ in range(3):
        conn = HTTPConnection(host, int(admin), timeout=2)
        try:
            conn.connect()
        except TimeoutError:
            # Never treat a slow HTTP response on an open socket as a denial.
            conn.close()
            continue
        conn.request("GET", "/metrics")
        response = conn.getresponse()
        metric = any(line.startswith(b"dumbwaiter_build_info{") for line in response)
        conn.close()
        return status, f"{response.status}+metric" if metric else f"{response.status}-no-metric"
    return status, "3x-connect-timeout"


if __name__ == "__main__":
    print(*probe(*sys.argv[1:]))
