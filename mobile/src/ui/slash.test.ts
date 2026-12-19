import {
  FALLBACK_MOBILE_COMMANDS,
  isBtwCommand,
  isSkillReloadCommand,
  isStopAllCommand,
  matchSlashCommands,
  parseModelCommand,
  skipsLocalEcho,
  slashPickerState,
} from './slash';

describe('slash command helpers', () => {
  const skills = [
    { name: 'pdf-reader', description: 'Read PDF files', kind: 'skill' as const },
    { name: 'deploy', description: 'Deploy app', kind: 'skill' as const },
  ];

  it('lists all built-ins and skills on bare "/"', () => {
    const res = slashPickerState('/', FALLBACK_MOBILE_COMMANDS, skills);
    expect(res.query).toBe('');
    expect(res.isSkillSub).toBe(false);
    expect(res.items.map((c) => c.name)).toContain('model');
    expect(res.items.map((c) => c.name)).toContain('pdf-reader');
  });

  it('ranks prefix matches before substring matches', () => {
    const res = matchSlashCommands(
      [
        { name: 'compact', description: '' },
        { name: 'trim', description: '' },
        { name: 'model', description: '' },
      ],
      'm',
    );
    expect(res.map((c) => c.name)).toEqual(['model', 'compact', 'trim']);
  });

  it('closes picker when exact command is typed without space', () => {
    const res = slashPickerState('/compact', FALLBACK_MOBILE_COMMANDS, skills);
    expect(res.query).toBeNull();
    expect(res.items).toEqual([]);
  });

  it('opens /skill subcommand and skill picker after "/skill "', () => {
    const res = slashPickerState('/skill ', FALLBACK_MOBILE_COMMANDS, skills);
    expect(res.isSkillSub).toBe(true);
    expect(res.query).toBe('skill ');
    expect(res.items.map((c) => c.name)).toEqual([
      'skill list',
      'skill reload',
      'skill pdf-reader',
      'skill deploy',
    ]);

    const filtered = slashPickerState('/skill de', FALLBACK_MOBILE_COMMANDS, skills);
    // 前缀命中排在子串命中（pdf-rea[de]r）之前
    expect(filtered.items.map((c) => c.name)).toEqual(['skill deploy', 'skill pdf-reader']);
  });

  it('parses /model, /btw, /stopall, /skill reload accurately', () => {
    expect(parseModelCommand('/model')).toBe('');
    expect(parseModelCommand('/model claude')).toBe('claude');
    expect(parseModelCommand('/modelx')).toBeNull();
    expect(isBtwCommand('/btw hi')).toBe(true);
    expect(isStopAllCommand('/stopall')).toBe(true);
    expect(isSkillReloadCommand('/skill reload')).toBe(true);
    expect(skipsLocalEcho('/btw hi')).toBe(true);
    expect(skipsLocalEcho('/commit')).toBe(true);
    expect(skipsLocalEcho('/commit all')).toBe(true);
    expect(skipsLocalEcho('/skill list')).toBe(true);
    expect(skipsLocalEcho('/skill deploy')).toBe(false);
    expect(skipsLocalEcho('/deploy')).toBe(false);
    expect(skipsLocalEcho('hello')).toBe(false);
    expect(FALLBACK_MOBILE_COMMANDS.map((c) => c.name)).toContain('commit');
  });
});
