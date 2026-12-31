-- The bars of all pairs are stored in the order of their arrival. This index holds the whole bars of one pair together.
-- It has its own file, so a stop during this large index does not repeat the indexes of file 017.
CREATE INDEX candles_bar_idx ON candles (instrument, granularity, time, open, high, low, close, volume);
