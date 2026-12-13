DROP TABLE portal_subscription_oauth;
DELETE FROM portal_commands WHERE scope LIKE 'subscription-oauth:%';
