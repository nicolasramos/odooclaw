"""``odoo_get_ar_ap_aging`` must name the tool that answers the question.

github.com/nicolasramos/odooclaw#82 (slice 2). The report behind the umbrella
issue is a user asking about a contact, the model calling a tool with a field
name that existed in an older Odoo, and Odoo answering a silent 500: the tool
claims to know how to do X, the instance disagrees, and the model is left with
nothing to correct itself with.

``odoo_get_ar_ap_aging`` still hand-lists the fields it needs on
``account.move`` (``payment_state``, ``move_type``, ``invoice_date_due``,
``amount_residual``, ``currency_id``). When this instance does not expose one
of them, ``search_read`` fails inside Odoo and the caller gets an opaque error.
The precondition turns that into an actionable one that names
``odoo_get_model_schema``, the tool that says what this instance actually has.

Two things the tests pin down, because both are easy to get wrong:

* the failing call must not reach ``search_read`` at all (that is the 500 the
  issue is about), and
* an unavailable schema is *not* a missing field: when ``fields_get`` is denied
  or empty the tool has no evidence, so it must proceed rather than refuse.
"""

from unittest.mock import MagicMock

import pytest

from odoo_mcp.core.client import OdooClient
from odoo_mcp.core.exceptions import OdooRPCError
from odoo_mcp.core.field_schema import reset_field_cache
from odoo_mcp.services.accounting_service import get_ar_ap_aging

#: The fields ``odoo_get_ar_ap_aging`` requires on ``account.move``.
COMPLETE_SCHEMA = {
    "state": {"type": "selection"},
    "name": {"type": "char"},
    "partner_id": {"type": "many2one"},
    "move_type": {"type": "selection"},
    "payment_state": {"type": "selection"},
    "invoice_date_due": {"type": "date"},
    "amount_residual": {"type": "monetary"},
    "currency_id": {"type": "many2one"},
}


@pytest.fixture(autouse=True)
def _isolated_schema_cache():
    reset_field_cache()
    yield
    reset_field_cache()


def _client(schema, rows=None):
    """A client whose ``fields_get`` answers *schema* and whose reads answer *rows*."""
    client = MagicMock(spec=OdooClient)
    client.model_exists.return_value = True

    def call_kw(model, method, *args, **kwargs):
        if method == "fields_get":
            return schema
        return rows if rows is not None else []

    client.call_kw.side_effect = call_kw
    return client


def test_missing_field_names_the_schema_tool_instead_of_failing_opaque():
    schema = {name: props for name, props in COMPLETE_SCHEMA.items() if name != "payment_state"}
    client = _client(schema)

    with pytest.raises(OdooRPCError) as excinfo:
        get_ar_ap_aging(client, sender_id=7)

    message = str(excinfo.value)
    assert "payment_state" in message, message
    assert "odoo_get_model_schema" in message, message
    assert "odoo_get_ar_ap_aging" in message, message
    assert "account.move" in message, message


def test_missing_field_never_reaches_search_read():
    """The whole point: the caller is told what is wrong instead of getting Odoo's 500."""
    schema = {name: props for name, props in COMPLETE_SCHEMA.items() if name != "move_type"}
    client = _client(schema)

    with pytest.raises(OdooRPCError):
        get_ar_ap_aging(client, sender_id=7)

    called_methods = [call.args[1] for call in client.call_kw.call_args_list if len(call.args) > 1]
    assert "search_read" not in called_methods, called_methods


def test_complete_schema_still_buckets_the_report():
    client = _client(
        COMPLETE_SCHEMA,
        rows=[
            {
                "id": 1,
                "name": "INV/001",
                "partner_id": [3, "ACME"],
                "move_type": "out_invoice",
                "invoice_date_due": "2026-03-01",
                "amount_residual": 150.0,
                "currency_id": [1, "EUR"],
            }
        ],
    )

    result = get_ar_ap_aging(client, sender_id=7, as_of="2026-06-01")

    assert result["ok"] is True
    assert result["totals"]["90_plus"] == 150.0


def test_unavailable_schema_is_not_a_missing_field():
    """``fields_get`` denied returns ``{}``: no evidence, so the tool must proceed."""
    client = _client({}, rows=[])

    result = get_ar_ap_aging(client, sender_id=7)

    assert result["ok"] is True
    methods = [call.args[1] for call in client.call_kw.call_args_list if len(call.args) > 1]
    assert "search_read" in methods, methods
