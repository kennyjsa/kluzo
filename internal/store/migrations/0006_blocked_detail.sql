-- The detail for a person of the move that left a node blocked, failed or
-- cancelled (node.transition.detail), docs/contracts/data-model.md. It is
-- cleared when the node goes back to work.
ALTER TABLE nodes ADD COLUMN blocked_detail TEXT;
