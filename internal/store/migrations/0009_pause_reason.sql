-- Why the workspace is paused: the trigger of the transition that paused it
-- (workspace.transition reason), empty while it is not paused. A workspace
-- paused for its budget ("budget") keeps its gates and integrations going.
ALTER TABLE workspace ADD COLUMN pause_reason TEXT;
