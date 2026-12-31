-- Removes WTICO_USD and NAS100_USD for good. The import of the old engine added them as copies of WTICO/USD and
-- NAS100/USD. A market with another group or source stays whole, and so does one that a trade, a position or an agent
-- names. The migration numbers have no gaps, so this file must stay.
CREATE TABLE temp.leftover_markets AS
  SELECT symbol FROM instruments
  WHERE symbol IN ('WTICO_USD', 'NAS100_USD') AND market = 'unknown' AND source = 'oanda'
    AND symbol NOT IN (
      SELECT instrument FROM trades
      UNION SELECT instrument FROM ledger_positions
      UNION SELECT instrument FROM ledger_trades
      UNION SELECT instrument FROM shadow_positions
      UNION SELECT instrument FROM agents);

DELETE FROM candle_spreads WHERE instrument IN (SELECT symbol FROM temp.leftover_markets);
DELETE FROM candles WHERE instrument IN (SELECT symbol FROM temp.leftover_markets);
DELETE FROM signals WHERE instrument IN (SELECT symbol FROM temp.leftover_markets);
DELETE FROM instruments WHERE symbol IN (SELECT symbol FROM temp.leftover_markets);

DROP TABLE temp.leftover_markets;
