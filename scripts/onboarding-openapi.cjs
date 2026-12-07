// Use the same response contracts for the operator UI and the documented endpoints.
module.exports = function onboardingContract({ add, schemas, schema, obj, array, str, bool, integer, uuid, priceDecimal, req, ts, vm, fs, path, root }) {
  const filename = path.join(root, 'web/components/product/onboarding-types.ts');
  const compiled = ts.transpileModule(fs.readFileSync(filename, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  });
  const mod = { exports: {} };
  vm.runInNewContext(compiled.outputText, { module: mod, exports: mod.exports, require: req });
  for (const name of ['Connection', 'ConnectionList', 'SourceModel', 'Inventory', 'Preview', 'Published', 'Preset', 'PresetList']) {
    schemas['Onboarding' + name] = schema(mod.exports[name]);
  }
  const base = '/v1/operators/{operatorId}/';
  function operator(method, url, title, response, input) {
    return add(method, base + url, title, 'Onboarding' + response, input, 'browser', { 'x-required-permission': 'catalog.manage' });
  }
  const connection = 'supplier-connections';
  const one = connection + '/{connectionId}';
  operator('get', connection, 'List platform supplier connections including existing API credentials', 'ConnectionList');
  operator('post', connection, 'Create a connection or update its reviewed endpoint and credential', 'Connection', obj({
    id: str, name: str, base_url: str, adapter: str, credential_id: str,
    expected_version: integer, enabled: bool, api_key: { ...str, writeOnly: true },
  }, ['name', 'base_url']));
  operator('get', one + '/models', 'Read the inventory for this exact credential and endpoint', 'Inventory');
  operator('post', one + '/models', 'Add manually supplied upstream IDs to the connection inventory', 'Inventory',
    obj({ models: str, operation: str }, ['models']));
  operator('post', one + '/discover', 'Read the upstream model directory with this credential', 'Inventory', obj({}));
  operator('post', one + '/verify', 'Run a billable probe of a selected upstream model and operation', 'SourceModel',
    obj({ model_id: str, operation: str, allow_media: bool }, ['model_id', 'operation']));
  const prices = { type: 'object', additionalProperties: priceDecimal };
  const target = obj({ operator_id: uuid, multiplier: priceDecimal, overrides: prices }, ['operator_id', 'multiplier']);
  const defaults = { retail_multiplier: priceDecimal, list: bool, targets: array(target), effective_at: { type: 'string', format: 'date-time' } };
  const row = obj({
    ...defaults, model_id: str, public_model_id: str, reference_provider: str, reference_model: str,
    operations: array(str), overrides: prices, update_existing: bool,
  }, ['model_id']);
  operator('get', 'onboarding/presets', 'Read saved pricing and authorization presets', 'PresetList');
  operator('post', 'onboarding/presets', 'Save a named preset at the specified revision', 'Preset',
    obj({ name: str, list: bool, retail_multiplier: priceDecimal, targets: array(target), version: integer }));
  const preview = operator('post', 'onboarding/preview', 'Review model matching, prices, routes, listing and direct grants', 'Preview',
    obj({ connection_id: str, defaults: obj(defaults, []), rows: { ...array(row), maxItems: 200 }, audit: bool },
      ['connection_id', 'defaults', 'rows']));
  preview.description = 'Requires platform catalog and sales permissions. Audit is read-only. A batch can review up to 200 model and direct buyer combinations.';
  const publish = operator('post', 'onboarding/publish', 'Publish selected eligible rows from the reviewed snapshot', 'Published',
    obj({ preview_id: uuid, model_ids: array(str) }));
  publish.description = 'Requires platform catalog and sales permissions. Each reviewed model is published atomically.';
};
