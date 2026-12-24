"""Dealer prices. The web shop and the invoice program both import this module."""
from decimal import Decimal, ROUND_HALF_UP

BASE_DISCOUNT = Decimal("0.32")      # every dealer, off the list price
VOLUME_STEPS = [(50, Decimal("0.06")), (20, Decimal("0.03"))]  # bikes in one order, extra discount
FREE_SHIPPING_FROM = Decimal("7500")
SHIPPING_PER_BIKE = Decimal("38")


class PriceError(ValueError):
    pass


def dealer_price(list_price, quantity, *, new_dealer=False):
    """Price of one bike for a dealer who orders `quantity` of them.

    A dealer in the first year (new_dealer) gets no volume discount.
    """
    if quantity < 1:
        raise PriceError("quantity must be at least 1")
    discount = BASE_DISCOUNT
    if not new_dealer:
        for least, extra in VOLUME_STEPS:
            if quantity >= least:
                discount += extra
                break
    return (Decimal(list_price) * (1 - discount)).quantize(Decimal("0.01"), ROUND_HALF_UP)


def shipping(order_total, bikes, express=False):
    """Shipping for an order. Express doubles the price and is never free."""
    if express:
        return SHIPPING_PER_BIKE * 2 * bikes
    if order_total >= FREE_SHIPPING_FROM:
        return Decimal("0")
    return SHIPPING_PER_BIKE * bikes
