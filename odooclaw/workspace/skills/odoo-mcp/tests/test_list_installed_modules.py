"""Tests for the list_installed_modules read allowlist (NRA-493).

ir.module.module is denied for writes, so the tool cannot go through
guard_model_access: it checks an explicit read allowlist instead and
must keep propagating the sender id to Odoo.
"""

from unittest.mock import MagicMock

import pytest

from odoo_mcp.core.exceptions import OdooSecurityError
from odoo_mcp.tools.records import list_installed_modules


@pytest.fixture
def mock_client():
    client = MagicMock()
    client.call_kw.return_value = [{"id": 1, "name": "base"}]
    return client


def test_lists_modules_although_the_model_is_denied_for_writes(mock_client):
    rows = list_installed_modules(mock_client, user_id=7)

    assert rows == [{"id": 1, "name": "base"}]
    mock_client.call_kw.assert_called_once_with(
        "ir.module.module",
        "search_read",
        args=[[("state", "=", "installed")]],
        kwargs={"fields": ["id", "name"]},
        sender_id=7,
    )


def test_rejects_the_call_when_the_read_allowlist_lacks_the_model(
    mock_client, monkeypatch
):
    monkeypatch.setattr("odoo_mcp.config.READ_ALLOWED_MODELS", set())

    with pytest.raises(OdooSecurityError):
        list_installed_modules(mock_client, user_id=7)

    mock_client.call_kw.assert_not_called()
