'use strict';

// The stage site is the same files served from /stage/; it reads the API's
// "stage" stage, which runs the Lambda's STAGE alias.
const IS_STAGE = window.location.pathname.startsWith('/stage/');
const API_URL = IS_STAGE
  ? 'https://l2lz9m58l2.execute-api.us-east-1.amazonaws.com/stage/mfl-scoring?output=json'
  : 'https://mfl-scoring.timkelsch.com/mfl-scoring?output=json';

// Start the request immediately; the script is deferred, so the DOM is ready
// by the time it runs, but the network call need not wait for anything else.
const scoringRequest = fetch(API_URL).then((response) => {
  if (!response.ok) throw new Error(`Request failed: ${response.status}`);
  return response.json();
});

// Sort keys for each sortable column. Every sortable column is numeric, so
// the first click sorts high-to-low, the second low-to-high, the third
// returns to the standings order.
const SORT_VALUES = {
  record: (t) => t.RecordMagic,
  pointsFor: (t) => t.PointsFor,
  pointScore: (t) => t.PointScore,
  recordScore: (t) => t.RecordScore,
  totalScore: (t) => t.TotalScore,
  allPlayRecord: (t) => t.AllPlayWins + t.AllPlayTies / 2,
  allPlayPct: (t) => t.AllPlayPercentage,
};

const state = {
  standings: [],
  live: null,
  includeLive: true,
  sort: null, // { key, dir: 'desc' | 'asc' }
};

const el = {
  status: document.getElementById('status'),
  scroll: document.getElementById('table-scroll'),
  body: document.getElementById('table-body'),
  liveSwitch: document.getElementById('live-switch'),
  liveToggle: document.getElementById('live-toggle'),
  liveWeek: document.getElementById('live-week'),
  sortHeaders: document.querySelectorAll('th[data-sort]'),
};

const oneDecimal = (n) => Number(n).toFixed(1);
// Championship points are whole or half points: show "10", "9.5".
const score = (n) => (Number.isInteger(Number(n)) ? String(Number(n)) : Number(n).toFixed(1));
const firstName = (name) => String(name || '').trim().split(/\s+/)[0];

function cell(text, className) {
  const td = document.createElement('td');
  td.textContent = text;
  if (className) td.className = className;
  return td;
}

function teamCell(team) {
  const th = document.createElement('th');
  th.scope = 'row';
  th.className = 'team-col';
  const name = document.createElement('span');
  name.className = 'team-name';
  name.textContent = team.name;
  th.append(name);
  const ownerName = firstName(team.owner_name);
  if (ownerName) {
    const owner = document.createElement('span');
    owner.className = 'owner';
    owner.textContent = ownerName;
    th.append(owner);
  }
  return th;
}

function rowFor(team) {
  const tr = document.createElement('tr');
  tr.append(
    teamCell(team),
    cell(team.Record),
    cell(oneDecimal(team.PointsFor)),
    cell(score(team.PointScore)),
    cell(score(team.RecordScore)),
    cell(score(team.TotalScore), 'total-col'),
    cell(team.AllPlayRecord),
    cell(team.AllPlayPercentageString),
  );
  return tr;
}

function visibleTeams() {
  const teams = state.includeLive && state.live ? state.live.franchise : state.standings;
  if (!state.sort) return teams;

  const value = SORT_VALUES[state.sort.key];
  const sign = state.sort.dir === 'desc' ? -1 : 1;
  // Array.prototype.sort is stable, so ties keep standings order.
  return [...teams].sort((a, b) => sign * (value(a) - value(b)));
}

function render() {
  const fragment = document.createDocumentFragment();
  for (const team of visibleTeams()) fragment.append(rowFor(team));
  el.body.replaceChildren(fragment);

  for (const th of el.sortHeaders) {
    if (state.sort && state.sort.key === th.dataset.sort) {
      th.setAttribute('aria-sort', state.sort.dir === 'desc' ? 'descending' : 'ascending');
    } else {
      th.removeAttribute('aria-sort');
    }
  }
}

function nextSort(key) {
  if (!state.sort || state.sort.key !== key) return { key, dir: 'desc' };
  if (state.sort.dir === 'desc') return { key, dir: 'asc' };
  return null;
}

function bindEvents() {
  for (const th of el.sortHeaders) {
    th.querySelector('button').addEventListener('click', () => {
      state.sort = nextSort(th.dataset.sort);
      render();
    });
  }
  el.liveToggle.addEventListener('change', () => {
    state.includeLive = el.liveToggle.checked;
    render();
  });
}

async function init() {
  if (IS_STAGE) {
    document.getElementById('stage-badge').hidden = false;
    document.title = `[STAGE] ${document.title}`;
  }
  bindEvents();
  try {
    const data = await scoringRequest;
    state.standings = data.franchise || [];
    state.live = data.live && data.live.franchise ? data.live : null;

    if (state.live) {
      el.liveWeek.textContent = state.live.week;
      el.liveToggle.checked = true;
      el.liveSwitch.hidden = false;
    }

    render();
    el.status.hidden = true;
    el.scroll.hidden = false;
  } catch (error) {
    console.error(error);
    el.status.textContent = 'Scores are unavailable right now. Try again in a minute.';
  }
}

init();
