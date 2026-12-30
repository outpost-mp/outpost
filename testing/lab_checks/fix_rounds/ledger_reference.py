"""One solution to test_ledger.py. It is never sent to the cluster: testing/lab_unit_test.py runs it, to show that the
tests the lab's long fix-round check asks a model to pass can all be passed."""
from decimal import Decimal, ROUND_HALF_EVEN

CENT = Decimal("0.01")


class LedgerError(Exception):
    pass


class Ledger:
    def __init__(self, rates=None):
        self.rates = {"EUR": Decimal("1")}
        for k, v in (rates or {}).items():
            self.rates[k] = Decimal(v)
        self.accounts, self.entries, self.reversed = {}, [], set()

    def open(self, name, currency="EUR", overdraft="0"):
        if not name or name != name.strip() or name in self.accounts:
            raise LedgerError("bad or duplicate name")
        if currency not in self.rates:
            raise LedgerError("unknown currency")
        limit = Decimal(overdraft)
        if limit < 0:
            raise LedgerError("negative overdraft")
        self.accounts[name] = (currency, limit)

    def _account(self, name):
        if name not in self.accounts:
            raise LedgerError(f"no account {name}")
        return self.accounts[name]

    def _amount(self, amount):
        if not isinstance(amount, str):
            raise LedgerError("amounts are strings")
        try:
            d = Decimal(amount)
        except ArithmeticError:
            raise LedgerError("not a number")
        if not d.is_finite() or d <= 0 or d != d.quantize(CENT):
            raise LedgerError("an amount is positive, with at most two decimals")
        return d

    def balance(self, name):
        self._account(name)
        return str(sum((e[2] if e[1] == name else Decimal(0) for e in self.entries), Decimal(0)).quantize(CENT))

    def _post(self, changes, note):
        tid = len({e[0] for e in self.entries}) + 1
        for name, delta in changes:
            _, limit = self.accounts[name]
            if delta < 0 and Decimal(self.balance(name)) + delta < -limit:
                raise LedgerError("insufficient funds")
        self.entries += [(tid, name, delta, note) for name, delta in changes]
        return tid

    def deposit(self, name, amount, note=""):
        self._account(name)
        return self._post([(name, self._amount(amount))], note or "deposit")

    def withdraw(self, name, amount, note=""):
        self._account(name)
        return self._post([(name, -self._amount(amount))], note or "withdrawal")

    def convert(self, amount, src, dst):
        if src not in self.rates or dst not in self.rates:
            raise LedgerError("unknown currency")
        return str((Decimal(amount) * self.rates[src] / self.rates[dst]).quantize(CENT, ROUND_HALF_EVEN))

    def transfer(self, src, dst, amount, note=""):
        a, b = self._account(src)[0], self._account(dst)[0]
        if src == dst:
            raise LedgerError("same account")
        d = self._amount(amount)
        got = Decimal(self.convert(d, a, b))
        if got <= 0:
            raise LedgerError("too small to arrive")
        return self._post([(src, -d), (dst, got)], note or "transfer")

    def reverse(self, tid):
        rows = [e for e in self.entries if e[0] == tid]
        if not rows or tid in self.reversed or rows[0][3].startswith("reversal of "):
            raise LedgerError("cannot be reversed")
        new = self._post([(e[1], -e[2]) for e in rows], f"reversal of {tid}")
        self.reversed.add(tid)
        return new

    def statement(self, name):
        cur, _ = self._account(name)
        lines, total = [f"{name} ({cur})"], Decimal(0)
        for tid, who, delta, note in self.entries:
            if who == name:
                total += delta
                lines.append(f"{tid:>4} {delta:>+12.2f} {total:>12.2f}  {note}")
        lines.append(f"balance {total:.2f} {cur}")
        return "\n".join(lines) + "\n"
