-- The copilot reads the news of one instrument over up to 14 days, newest first.
CREATE INDEX news_time_idx ON news (instrument, time);
