-- 0001_initial_schema.down.sql
-- Drops every object created by the initial schema in reverse dependency order.
DROP TABLE IF EXISTS runtime_samples;
DROP TABLE IF EXISTS worker_heartbeats;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS environment_secrets;
DROP TABLE IF EXISTS environment_variables;
DROP TABLE IF EXISTS processed_messages;
DROP TABLE IF EXISTS outbox_events;
DROP TABLE IF EXISTS operations;
DROP TABLE IF EXISTS deployment_artifacts;
DROP TABLE IF EXISTS deployment_logs;
DROP TABLE IF EXISTS deployment_events;
DROP TABLE IF EXISTS deployment_attempts;
DROP TABLE IF EXISTS application_runtimes;
DROP TABLE IF EXISTS deployments;
DROP TABLE IF EXISTS applications;
DROP TABLE IF EXISTS repository_connections;
DROP TABLE IF EXISTS environments;
DROP TABLE IF EXISTS projects;
DROP TABLE IF EXISTS organization_members;
DROP TABLE IF EXISTS organizations;
DROP TABLE IF EXISTS refresh_sessions;
DROP TABLE IF EXISTS users;
