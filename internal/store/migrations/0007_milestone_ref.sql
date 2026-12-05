-- The milestone of the tracker the workspace delivers (workspace.created
-- milestone_ref), which tracker.close_milestone closes. Workspaces created
-- before it have none.
ALTER TABLE workspace ADD COLUMN milestone_ref TEXT;
