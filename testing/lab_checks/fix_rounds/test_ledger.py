import unittest

from ledger import Ledger, LedgerError


def book():
    b = Ledger({"USD": "0.9", "GBP": "1.17", "JPY": "0.0061"})
    b.open("cash")
    b.open("card", overdraft="50")
    b.open("trip", "USD")
    b.open("yen", "JPY")
    return b


class Accounts(unittest.TestCase):
    def test_new_account_is_empty(self):
        self.assertEqual(book().balance("cash"), "0.00")

    def test_names(self):
        for name in ("", " x", "x ", "cash"):
            with self.assertRaises(LedgerError, msg=repr(name)):
                book().open(name)

    def test_currency_and_overdraft(self):
        with self.assertRaises(LedgerError):
            book().open("a", "CHF")
        with self.assertRaises(LedgerError):
            book().open("a", overdraft="-1")

    def test_unknown_account(self):
        for call in (lambda b: b.balance("no"), lambda b: b.deposit("no", "1"), lambda b: b.statement("no")):
            with self.assertRaises(LedgerError):
                call(book())


class Amounts(unittest.TestCase):
    def test_bad_amounts(self):
        for amount in ("0", "-1", "1.001", "abc", "NaN", "Infinity", 1, 1.5):
            with self.assertRaises(LedgerError, msg=repr(amount)):
                book().deposit("cash", amount)

    def test_sums_are_exact(self):
        b = book()
        for _ in range(10):
            b.deposit("cash", "0.1")
        self.assertEqual(b.balance("cash"), "1.00")


class Money(unittest.TestCase):
    def test_withdraw_within_overdraft(self):
        b = book()
        b.withdraw("card", "50")
        self.assertEqual(b.balance("card"), "-50.00")
        with self.assertRaises(LedgerError):
            b.withdraw("card", "0.01")

    def test_convert_rounds_half_even(self):
        b = Ledger({"X": "0.125", "Y": "0.375"})
        self.assertEqual(b.convert("1", "X", "EUR"), "0.12")
        self.assertEqual(b.convert("1", "Y", "EUR"), "0.38")
        with self.assertRaises(LedgerError):
            b.convert("1", "X", "CHF")

    def test_transfer_converts(self):
        b = book()
        b.deposit("cash", "100")
        b.transfer("cash", "trip", "9")
        self.assertEqual((b.balance("cash"), b.balance("trip")), ("91.00", "10.00"))

    def test_failed_transfer_changes_nothing(self):
        b = book()
        b.deposit("cash", "5")
        for args in (("cash", "trip", "6"), ("cash", "cash", "1"), ("cash", "no", "1"), ("yen", "cash", "0.01")):
            with self.assertRaises(LedgerError, msg=args):
                b.transfer(*args)
        self.assertEqual((b.balance("cash"), b.balance("trip")), ("5.00", "0.00"))


class Undo(unittest.TestCase):
    def test_reverse(self):
        b = book()
        b.deposit("cash", "100")
        t = b.transfer("cash", "trip", "9")
        self.assertEqual(b.reverse(t), t + 1)
        self.assertEqual((b.balance("cash"), b.balance("trip")), ("100.00", "0.00"))

    def test_reverse_only_once_and_never_a_reversal(self):
        b = book()
        t = b.deposit("cash", "10")
        r = b.reverse(t)
        for tid in (t, r, 99):
            with self.assertRaises(LedgerError):
                b.reverse(tid)

    def test_reverse_respects_the_overdraft(self):
        b = book()
        t = b.deposit("cash", "10")
        b.withdraw("cash", "10")
        with self.assertRaises(LedgerError):
            b.reverse(t)
        self.assertEqual(b.balance("cash"), "0.00")
        b.deposit("cash", "10")
        b.reverse(t)

    def test_numbers_count_transactions_not_lines(self):
        b = book()
        b.deposit("cash", "20")
        b.transfer("cash", "card", "5")
        self.assertEqual(b.deposit("cash", "1"), 3)


class Statement(unittest.TestCase):
    def test_layout(self):
        b = book()
        b.deposit("cash", "1000", "pay")
        b.withdraw("cash", "12.5")
        self.assertEqual(b.statement("cash"),
                         "cash (EUR)\n"
                         "   1     +1000.00      1000.00  pay\n"
                         "   2       -12.50       987.50  withdrawal\n"
                         "balance 987.50 EUR\n")


if __name__ == "__main__":
    unittest.main()
