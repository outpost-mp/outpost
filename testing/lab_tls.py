"""TLS for the lab scripts: the controller's certificate is self-signed, so it is pinned by its SHA-256 instead."""
import hashlib
import ssl


class PinnedContext(ssl.SSLContext):
    """Skips the chain check, and once `pin` is set (hex SHA-256) refuses every connection whose certificate is another
    one. Checked on each connection, right after the handshake and before anything is sent: checking one connection up
    front says nothing about the next, which may be the one that carries the password."""
    pin = ""

    def __new__(cls):
        ctx = super().__new__(cls, ssl.PROTOCOL_TLS_CLIENT)
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        return ctx

    def __init__(self):
        pass

    def wrap_socket(self, *args, **kw):
        s = super().wrap_socket(*args, **kw)
        if self.pin and hashlib.sha256(s.getpeercert(binary_form=True) or b"").hexdigest() != self.pin:
            s.close()
            raise ssl.SSLError("the controller's certificate is not the one in OUTPOST_LAB_FINGERPRINT; nothing was sent")
        return s
