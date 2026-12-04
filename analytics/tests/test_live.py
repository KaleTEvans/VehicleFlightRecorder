"""Real Go live-schema exports; no hardware or physical result is simulated as fact."""
import json
import os
from pathlib import Path
import shutil
import subprocess

import pytest
from vehicle_flight_recorder.session import load_session, ValidationError, IncompleteSessionError
from vehicle_flight_recorder.incidents import reconstruct


@pytest.fixture(scope='module')
def live_exports(tmp_path_factory):
    root = Path(__file__).resolve().parents[2]
    output = tmp_path_factory.mktemp('live')
    binary = output/'live-fixture'
    env = os.environ | {'GOCACHE': str(root/'.cache/go-build'), 'GOMODCACHE': str(root/'.cache/go-mod')}
    subprocess.run(['go','build','-o',str(binary),'./cmd/live-fixture'], cwd=root/'core', env=env, check=True)
    exports = {}
    for scenario in ('healthy','reconnect','malformed','unsupported','timeout'):
        run = subprocess.run([str(binary),'--output',str(output/scenario),'--scenario',scenario], check=True, capture_output=True, text=True)
        exports[scenario] = Path(run.stdout.strip())
    return exports


@pytest.mark.parametrize('scenario', ['healthy','reconnect','malformed','unsupported','timeout'])
def test_live_replay_and_manual_reconstruction(live_exports, scenario):
    result = load_session(live_exports[scenario])
    report = result['live']['capability_report']
    assert result['schema_version'] == 2 and result['source'] == 'obd-live'
    assert result['live']['origin'] == 'scripted-fixture' and report['physical_validation'] is False
    assert report['report_version'] == 2 and report['observation_count'] == result['observation_count']
    assert result['incident_count'] == 1 and result['incidents'][0]['manual'] is True
    incident = result['incidents'][0]
    if scenario == 'reconnect':
        assert report['generation'] == 2
        assert incident['status'] == 'partial' and incident['coverage_gaps']
    else: assert incident['status'] == 'captured'
    if scenario == 'timeout': assert report['outcomes']['timeout'] == 1
    if scenario == 'malformed': assert report['outcomes']['partial'] > 0
    if scenario == 'unsupported': assert set(result['signal_coverage']) == {'electrical.adapter_voltage'}
    detail = reconstruct(live_exports[scenario], incident['incident_id'])
    assert detail


@pytest.mark.parametrize('mutation', ['raw','raw_missing','value','reference','generation','measurement','canonical_missing','schema','origin','unknown','initialization','schedule'])
def test_live_corruption_rejected(live_exports, tmp_path, mutation):
    path = tmp_path/'session'
    shutil.copytree(live_exports['healthy'],path)
    if mutation in ('raw','raw_missing'):
        file = path/'raw/transport.jsonl'; rows = file.read_text().splitlines()
        if mutation == 'raw':
            row = json.loads(rows[0]); row['bytes_base64'] = 'QVRaDQ=='; rows[0] = json.dumps(row)
        else: rows.pop()
        file.write_text('\n'.join(rows)+'\n')
    elif mutation in ('value','reference','generation','measurement','canonical_missing'):
        file = path/'observations.jsonl'; rows = file.read_text().splitlines(); row = json.loads(rows[0])
        if mutation == 'value': row['value'] += 1
        if mutation == 'reference': row['provenance']['raw_refs'] = [1]
        if mutation == 'generation': row['provenance']['generation'] += 1
        if mutation == 'measurement': row['provenance']['measurement_unix_ms'] = row['timestamp_unix_ms']
        rows[0] = json.dumps(row)
        if mutation == 'canonical_missing': rows.pop()
        file.write_text('\n'.join(rows)+'\n')
    elif mutation in ('schema','origin','unknown'):
        file = path/'session.json'; row = json.loads(file.read_text())
        if mutation == 'schema': row['schema_version'] = 1
        if mutation == 'origin': row['live']['origin'] = 'physical'
        if mutation == 'unknown': row['enhanced'] = True
        file.write_text(json.dumps(row))
    else:
        file = path/'capability.json'; row = json.loads(file.read_text())
        if mutation == 'initialization': row['transactions'][14]['adapter_status'] = ['34']
        else: row['schedule'][-1]['interval_ns'] = 1
        file.write_text(json.dumps(row))
    with pytest.raises(ValidationError): load_session(path)


def test_interrupted_live_prefix_requires_opt_in(live_exports, tmp_path):
    path = tmp_path/'session'; shutil.copytree(live_exports['healthy'],path)
    file = path/'session.json'; metadata = json.loads(file.read_text())
    metadata['state'] = 'recording'; metadata['end_time_unix_ms'] = None
    metadata['observation_count'] = metadata['event_count'] = metadata['incident_count'] = 0
    file.write_text(json.dumps(metadata))
    # A report checkpoint may precede the last canonical write at interruption.
    file = path/'observations.jsonl'; rows = file.read_text().splitlines(); removed = json.loads(rows.pop()); file.write_text('\n'.join(rows)+'\n')
    events = path/'events.jsonl'
    prefix = [row for row in events.read_text().splitlines() if json.loads(row)['record_sequence'] < removed['record_sequence']]
    events.write_text('\n'.join(prefix)+'\n')
    with pytest.raises(IncompleteSessionError): load_session(path)
    result = load_session(path, allow_incomplete=True)
    assert result['status'] == 'incomplete'
    assert result['live']['uncommitted_report_observations'] == 1


@pytest.fixture(scope='module')
def diagnostic_exports(tmp_path_factory):
    root = Path(__file__).resolve().parents[2]
    output = tmp_path_factory.mktemp('diagnostic')
    binary = output/'live-fixture'
    env = os.environ | {'GOCACHE': str(root/'.cache/go-build'), 'GOMODCACHE': str(root/'.cache/go-mod')}
    subprocess.run(['go','build','-o',str(binary),'./cmd/live-fixture'], cwd=root/'core', env=env, check=True)
    result = {}
    for scenario in ('no_data','recovery'):
        run = subprocess.run([str(binary),'--output',str(output/scenario),'--workload','discovery_diagnostic','--scenario',scenario], check=True, capture_output=True, text=True)
        result[scenario] = Path(run.stdout.strip())
    return result


@pytest.mark.parametrize('scenario', ['no_data','recovery'])
def test_diagnostic_raw_replay_preserves_unknown_and_recovery(diagnostic_exports, scenario):
    result = load_session(diagnostic_exports[scenario])
    assert result['live']['capability_report']['status'] == 'valid'
    assert result['incident_count'] == 0
    report = json.loads((diagnostic_exports[scenario]/'capability.json').read_text())
    assert report['configuration']['initialization_version'] == 'obdlink-stp33-diagnostic-2'
    assert len([tx for tx in report['transactions'] if tx['key']=='support']) >= 3
    assert any(tx['key']=='can_status' and tx['outcome']=='ok' for tx in report['transactions'])
    if scenario == 'no_data':
        assert set(result['signal_coverage']) == {'electrical.adapter_voltage'}
        assert report['capabilities'] and all(c['ecu']=='adapter' and c['key']=='adapter_voltage' for c in report['capabilities'])
    else:
        assert set(result['signal_coverage']) == {'electrical.adapter_voltage','powertrain.engine.rpm','powertrain.coolant.temperature'}


@pytest.mark.parametrize('mutation', ['version','baud','status','workload'])
def test_diagnostic_profile_or_status_corruption_rejected(diagnostic_exports, tmp_path, mutation):
    path = tmp_path/'session'
    shutil.copytree(diagnostic_exports['no_data'], path)
    report_path=path/'capability.json'
    report=json.loads(report_path.read_text())
    if mutation=='version': report['configuration']['initialization_version']='obdlink-stp33-runtime-1'
    if mutation=='workload': report['configuration']['workload']='combined'
    if mutation=='baud': next(tx for tx in report['transactions'] if tx['key']=='init_baud_check')['adapter_status']=['250000']
    if mutation=='status': next(tx for tx in report['transactions'] if tx['key']=='can_status')['adapter_status']=['T:OFF R:FF']
    report_path.write_text(json.dumps(report))
    with pytest.raises(ValidationError): load_session(path)


@pytest.fixture(scope='module')
def handoff_exports(tmp_path_factory):
    root=Path(__file__).resolve().parents[2]
    output=tmp_path_factory.mktemp('handoff')
    binary=output/'live-fixture'
    env=os.environ|{'GOCACHE':str(root/'.cache/go-build'),'GOMODCACHE':str(root/'.cache/go-mod')}
    subprocess.run(['go','build','-o',str(binary),'./cmd/live-fixture'],cwd=root/'core',env=env,check=True)
    result={}
    for scenario in ('handoff_retained','handoff_unknown','handoff_timeout'):
        run=subprocess.run([str(binary),'--output',str(output/scenario),'--workload','adapter_handoff','--scenario',scenario],check=True,capture_output=True,text=True)
        result[scenario]=Path(run.stdout.strip())
    return result


@pytest.mark.parametrize('scenario',['handoff_retained','handoff_unknown','handoff_timeout'])
def test_adapter_only_handoff_replay(handoff_exports,scenario):
    result=load_session(handoff_exports[scenario])
    assert result['state']=='complete' and result['observation_count']==0 and result['incident_count']==0
    report=json.loads((handoff_exports[scenario]/'capability.json').read_text())
    assert report['protocol_profile']=='adapter-state-only'
    assert report['configuration']['selected_protocol']=='unmodified-adapter-state'
    assert set(t['key'] for t in report['transactions']) <= {'init_previous_protocol','init_previous_description','init_previous_baud'}
    assert not report['observations'] and not report['capabilities']
    if scenario=='handoff_timeout':assert report['transactions'][0]['outcome']=='timeout'
    else:assert len(report['transactions'])==3 and report['transactions'][0]['adapter_status']==(['34'] if scenario=='handoff_retained' else ['AUTO'])


@pytest.mark.parametrize('mutation',['profile','version','readback','scope'])
def test_handoff_does_not_invent_vehicle_configuration(handoff_exports,tmp_path,mutation):
    path=tmp_path/'session';shutil.copytree(handoff_exports['handoff_retained'],path)
    report_path=path/'capability.json';report=json.loads(report_path.read_text())
    if mutation=='profile':report['configuration']['selected_protocol']='ISO15765-4-CAN11-500'
    if mutation=='version':report['configuration']['initialization_version']='obdlink-stp33-diagnostic-2'
    if mutation=='readback':report['transactions'][0]['adapter_status']=['33']
    if mutation=='scope':report['protocol_profile']='can11-single-frame-headers-pci'
    report_path.write_text(json.dumps(report))
    with pytest.raises(ValidationError):load_session(path)

@pytest.fixture(scope='module')
def can29_exports(tmp_path_factory):
    root=Path(__file__).resolve().parents[2]
    output=tmp_path_factory.mktemp('can29')
    binary=output/'live-fixture'
    env=os.environ|{'GOCACHE':str(root/'.cache/go-build'),'GOMODCACHE':str(root/'.cache/go-mod')}
    subprocess.run(['go','build','-o',str(binary),'./cmd/live-fixture'],cwd=root/'core',env=env,check=True)
    result={}
    for scenario in ('healthy','no_data','recovery','malformed','timeout','reconnect','unsupported'):
        run=subprocess.run([str(binary),'--output',str(output/scenario),'--workload','can29_diagnostic','--scenario',scenario],check=True,capture_output=True,text=True)
        result[scenario]=Path(run.stdout.strip())
    return result


@pytest.mark.parametrize('scenario',['healthy','no_data','recovery','malformed','timeout','reconnect','unsupported'])
def test_can29_profile_independent_replay(can29_exports,scenario):
    result=load_session(can29_exports[scenario])
    report=json.loads((can29_exports[scenario]/'capability.json').read_text())
    assert result['profile_id']=='generic-obd-can29-500'
    assert report['protocol_profile']=='can29-normal-fixed-single-frame-headers-pci'
    assert report['configuration']['initialization_version']=='obdlink-stp34-diagnostic-1'
    assert report['configuration']['selected_protocol']=='ISO15765-4-CAN29-500'
    assert not result['incidents']
    assert all(o['ecu']=='adapter' or (len(o['ecu'])==8 and o['ecu'].startswith('18DAF1')) for o in report['observations'])
    if scenario in ('no_data','unsupported'):
        assert set(result['signal_coverage'])=={'electrical.adapter_voltage'}
    else:
        assert set(result['signal_coverage'])=={'electrical.adapter_voltage','powertrain.engine.rpm','powertrain.coolant.temperature'}
        assert {'18DAF110','18DAF118'} <= {c['ecu'] for c in report['capabilities']}
    if scenario=='timeout': assert result['live']['capability_report']['outcomes']['timeout']>=1
    if scenario=='reconnect': assert report['generation']==2
    if scenario=='malformed': assert result['live']['capability_report']['outcomes']['partial']>=1


@pytest.mark.parametrize('mutation',['metadata','catalog','protocol','initialization','header','readback','destination'])
def test_can29_scope_and_raw_corruption_rejected(can29_exports,tmp_path,mutation):
    import base64
    path=tmp_path/'session';shutil.copytree(can29_exports['healthy'],path)
    if mutation=='metadata':
        p=path/'session.json';data=json.loads(p.read_text());data['profile_id']='generic-obd-can11-500';p.write_text(json.dumps(data))
    else:
        p=path/'capability.json';data=json.loads(p.read_text())
        if mutation=='catalog': data['catalog_version']='standard-live-can11-1'
        if mutation=='protocol': data['configuration']['selected_protocol']='ISO15765-4-CAN11-500'
        if mutation=='initialization': data['configuration']['initialization_version']='obdlink-stp33-diagnostic-2'
        if mutation=='readback': next(t for t in data['transactions'] if t['key']=='init29_protocol_check')['adapter_status']=['33']
        if mutation in ('header','destination'):
            # Change both copies of the ledger, forcing independent command or
            # responder validation rather than only the ledger-equality check.
            for row in data['raw']:
                raw=base64.b64decode(row['bytes_base64'])
                raw=raw.replace(b'ATSH18DB33F1',b'ATSH000007DF') if mutation=='header' else raw.replace(b'18DAF110',b'18DA1010')
                row['bytes_base64']=base64.b64encode(raw).decode()
            (path/'raw/transport.jsonl').write_text(''.join(json.dumps(r)+'\n' for r in data['raw']))
        p.write_text(json.dumps(data))
    with pytest.raises(ValidationError):load_session(path)


def test_independent_can29_parser_address_and_duplicate_isolation():
    from vehicle_flight_recorder.acquisition import replay_values,support_bits
    assert replay_values('rpm',b'18 DA F1 10 04 41 0C 1A F8\r>',True)=={'18DAF110':1726}
    assert replay_values('rpm',b'7E8 04 41 0C 1A F8\r>',True)=={}
    assert replay_values('rpm',b'18DAF110 04 41 0C 1A F8\r>',False)=={}
    for address in ('18DA10F1','18DB33F1','18DAF1F1','38DAF110'):
        assert replay_values('rpm',f'{address} 04 41 0C 1A F8\r>'.encode(),True)=={}
    assert replay_values('rpm',b'18DAF110 04 41 0C 00 00\r18DAF110 broken\r18DAF118 04 41 0C 0F A0\r>',True)=={'18DAF118':1000}
    assert support_bits(b'18DAF110 06 41 00 08 10 00 00\r18DAF110 broken\r>',True)=={}

@pytest.fixture(scope='module')
def regular_can29_exports(tmp_path_factory):
    root=Path(__file__).resolve().parents[2]
    output=tmp_path_factory.mktemp('regular-can29')
    binary=output/'live-fixture'
    env=os.environ|{'GOCACHE':str(root/'.cache/go-build'),'GOMODCACHE':str(root/'.cache/go-mod')}
    subprocess.run(['go','build','-o',str(binary),'./cmd/live-fixture'],cwd=root/'core',env=env,check=True)
    cases=[('combined','healthy'),('rpm_only','healthy'),('coolant_only','healthy'),('voltage_only','healthy'),('combined','reconnect'),('combined','no_data'),('combined','timeout')]
    exports={}
    for workload,scenario in cases:
        run=subprocess.run([str(binary),'--output',str(output/f'{workload}-{scenario}'),'--profile','can29','--workload',workload,'--scenario',scenario],check=True,capture_output=True,text=True)
        exports[workload,scenario]=Path(run.stdout.strip())
    return exports


@pytest.mark.parametrize('workload,scenario',[('combined','healthy'),('rpm_only','healthy'),('coolant_only','healthy'),('voltage_only','healthy'),('combined','reconnect'),('combined','no_data'),('combined','timeout')])
def test_regular_can29_manual_replay(regular_can29_exports,workload,scenario):
    path=regular_can29_exports[workload,scenario]
    result=load_session(path)
    report=json.loads((path/'capability.json').read_text())
    assert result['profile_id']=='generic-obd-can29-500'
    assert report['configuration']['initialization_version']=='obdlink-stp34-runtime-1'
    assert report['protocol_profile']=='can29-normal-fixed-single-frame-headers-pci'
    assert not any(t['key']=='can_status' for t in report['transactions'])
    expected={'combined':{'powertrain.engine.rpm','powertrain.coolant.temperature','electrical.adapter_voltage'},'rpm_only':{'powertrain.engine.rpm'},'coolant_only':{'powertrain.coolant.temperature'},'voltage_only':{'electrical.adapter_voltage'}}[workload]
    if scenario=='no_data':expected={'electrical.adapter_voltage'}
    assert set(result['signal_coverage'])==expected
    incident=result['incidents'][0]
    assert incident['manual'] is True
    assert incident['status']==('partial' if scenario=='reconnect' else 'captured')
    assert reconstruct(path,incident['incident_id'])
    if scenario=='reconnect': assert report['generation']==2
    if scenario=='timeout': assert result['live']['capability_report']['outcomes']['timeout']>=1
    if workload=='voltage_only': assert not any(t['key'] in {'support','rpm','coolant'} for t in report['transactions'])


@pytest.mark.parametrize('mutation',['initialization','diagnostic_schedule','metadata_profile','metadata_envelope','workload','selected_protocol'])
def test_regular_can29_contract_rejects_crossed_configuration(regular_can29_exports,tmp_path,mutation):
    path=tmp_path/'session';shutil.copytree(regular_can29_exports['combined','healthy'],path)
    report_path=path/'capability.json';report=json.loads(report_path.read_text())
    if mutation=='initialization':report['configuration']['initialization_version']='obdlink-stp34-diagnostic-1'
    if mutation=='diagnostic_schedule':next(s for s in report['schedule'] if s['key']=='support')['interval_ns']=15*10**9
    if mutation=='selected_protocol':report['configuration']['selected_protocol']='ISO15765-4-CAN11-500'
    if mutation in ('metadata_profile','metadata_envelope','workload'):
        p=path/'session.json';metadata=json.loads(p.read_text())
        if mutation=='metadata_profile':metadata['live']['protocol_profile']='can11-single-frame-headers-pci'
        elif mutation=='metadata_envelope':
            metadata['profile_id']='generic-obd-can11-500'
            metadata['live']['protocol_profile']='can11-single-frame-headers-pci'
            metadata['live']['catalog_version']='standard-live-can11-1'
        else:metadata['live']['workload']='can29_diagnostic';report['configuration']['workload']='can29_diagnostic'
        p.write_text(json.dumps(metadata))
    report_path.write_text(json.dumps(report))
    with pytest.raises(ValidationError):load_session(path)


@pytest.mark.parametrize('profile,scenario', [('can11', 'healthy'), ('can29', 'reconnect'),
                                               ('can29', 'unsupported'), ('can29', 'no_data')])
def test_expanded_standard_workload_replays_raw_evidence(live_exports, tmp_path, profile, scenario):
    binary = live_exports['healthy'].parent.parent/'live-fixture'
    run = subprocess.run([str(binary), '--output', str(tmp_path/'expanded'),
                          '--workload', 'standard_expanded', '--profile', profile,
                          '--scenario', scenario], check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    load_session(path)
    report = json.loads((path/'capability.json').read_text())
    expected = {'powertrain.vehicle.speed': 50, 'powertrain.oil.temperature': 100,
                'powertrain.fuel.rate': 12, 'powertrain.fuel.trim.short.bank1': 12.5,
                'powertrain.fuel.trim.long.bank1': -12.5, 'powertrain.fuel.trim.short.bank2': 0,
                'powertrain.fuel.trim.long.bank2': 1.5625}
    if scenario == 'no_data':
        expected.pop('powertrain.fuel.rate')
        assert any(t['key'] == 'fuel_rate' and t['outcome'] == 'no_data' for t in report['transactions'])
        assert all(o['signal_id'] != 'powertrain.fuel.rate' for o in report['observations'])
    if scenario == 'unsupported':
        assert not any(t['key'] in {'support20', 'support40', 'speed', 'fuel_rate'}
                       for t in report['transactions'])
        return
    for signal, value in expected.items():
        assert {o['value'] for o in report['observations'] if o['signal_id'] == signal} == {value}
    from vehicle_flight_recorder.discovery import inventory
    rows = {row["pid"]: row for row in inventory(path)["pids"]}
    assert rows["0D"]["signal"] == "powertrain.vehicle.speed"
    assert all(series["samples"] > 1 and series["longest_between_samples_seconds"] > 0
               for series in rows["0D"]["observed"])
    if scenario == "no_data":
        assert rows["5E"]["outcomes"]["no_data"] > 0
        assert not rows["5E"]["observed"]
    if scenario == 'reconnect':
        assert {o['generation'] for o in report['observations']
                if o['signal_id'] == 'powertrain.fuel.rate'} == {1, 2}


@pytest.mark.parametrize("scenario", ["healthy", "unsupported"])
def test_bounded_discovery_session_exports_and_inventories_raw_replies(live_exports, tmp_path, scenario):
    from vehicle_flight_recorder.discovery import inventory

    binary = live_exports["healthy"].parent.parent / "live-fixture"
    run = subprocess.run([str(binary), "--output", str(tmp_path / "discovery"),
                          "--workload", "standard_pid_discovery", "--profile", "can29",
                          "--scenario", scenario], check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    session = load_session(path)
    assert session["state"] == "complete"
    assert session["observation_count"] == 0
    events = [json.loads(row) for row in (path / "events.jsonl").read_text().splitlines()]
    assert any(event.get("attributes", {}).get("reason") == "pid_discovery_completed" for event in events)
    report = json.loads((path / "capability.json").read_text())
    requests = [t["key"] for t in report["transactions"] if t["key"].startswith("mode01_")]
    summary = inventory(path)
    if scenario == "unsupported":
        assert requests == ["mode01_00"]
        assert summary["pids"] == []
    else:
        assert requests[:3] == ["mode01_00", "mode01_20", "mode01_40"]
        assert len(requests) == len(set(requests)) == 12
        rows = {row["pid"]: row for row in summary["pids"]}
        assert rows["0D"]["raw_probe_payloads"] == {"18DAF110": "32"}
        assert rows["5E"]["raw_probe_payloads"] == {"18DAF110": "00f0"}
        assert summary["unread_continuation_blocks"] == []


def test_standard_diagnostic_recording_preserves_shortlist_cadence(live_exports, tmp_path):
    from vehicle_flight_recorder.discovery import inventory

    binary = live_exports["healthy"].parent.parent / "live-fixture"
    run = subprocess.run([str(binary), "--output", str(tmp_path / "diagnostic"),
                          "--workload", "standard_diagnostic_recording", "--profile", "can29"],
                         check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    summary = load_session(path)
    report = json.loads((path / "capability.json").read_text())
    results = {row["pid"]: row for row in inventory(path)["pids"]}
    assert summary["state"] == "complete"
    expected = {
        "powertrain.engine.calculated_load": 100,
        "powertrain.intake.manifold_pressure": 64,
        "powertrain.intake.temperature": 29,
        "powertrain.throttle.position": 20,
        "powertrain.fuel.rail_pressure_gauge": 10240,
    }
    for signal, value in expected.items():
        assert {o["value"] for o in report["observations"] if o["signal_id"] == signal} == {value}
    for pid in ("04", "0B", "0C", "0D", "0F", "11", "23"):
        series = results[pid]["observed"]
        assert series and any(row["samples"] > 1 for row in series)
    assert all(tx["key"] not in {"support40", "oil_temperature", "fuel_rate"} for tx in report["transactions"])


def test_standard_fault_scan_exports_code_status_and_freeze_frame(live_exports, tmp_path):
    binary = live_exports["healthy"].parent.parent / "live-fixture"
    run = subprocess.run([str(binary), "--output", str(tmp_path / "fault-scan"),
                          "--workload", "standard_fault_scan", "--profile", "can29"],
                         check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    assert load_session(path)["state"] == "complete"
    report_path = path / "capability.json"
    report = json.loads(report_path.read_text())
    transactions = {tx["id"]: tx for tx in report["transactions"]}
    replies = {transactions[row["transaction_id"]]["key"]: row["responders"]
               for row in report["fault_results"]}
    assert replies["pending_codes"][0]["codes"] == ["P0133", "P0300", "C0300"]
    assert replies["confirmed_codes"][1]["outcome"] == "no_codes"
    assert replies["monitor_status"][0]["mil"] is True
    assert replies["freeze_frame_dtc"][0]["codes"] == ["P0133"]
    assert any(tx["key"] == "permanent_codes" and tx["outcome"] == "no_data"
               for tx in report["transactions"])
    assert any(row.get("attributes", {}).get("reason") == "fault_scan_completed"
               for row in map(json.loads, (path / "events.jsonl").read_text().splitlines()))
    replies["confirmed_codes"][0]["codes"] = ["P0001"]
    report_path.write_text(json.dumps(report))
    with pytest.raises(ValidationError, match="results differ from raw evidence"):
        load_session(path)


def test_diagnostic_cadence_prioritizes_speed_and_rpm_at_observed_link_timing(live_exports, tmp_path):
    from statistics import median

    binary = live_exports["healthy"].parent.parent / "live-fixture"
    run = subprocess.run([str(binary), "--output", str(tmp_path / "cadence"),
                          "--workload", "standard_diagnostic_recording", "--profile", "can29",
                          "--scenario", "physical_cadence"], check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    result = load_session(path)
    report = json.loads((path / "capability.json").read_text())
    assert report["configuration"]["polling_policy"] == "prioritize-rpm-speed-1"
    assert len(result["signal_coverage"]) == 13
    for signal in ("powertrain.engine.rpm", "powertrain.vehicle.speed"):
        times = [row["receive_ns"] / 10**9 for row in report["observations"]
                 if row["signal_id"] == signal and row["ecu"] == "18DAF110"]
        gaps = [after - before for before, after in zip(times, times[1:])]
        assert len(times) >= 50
        assert median(gaps) < 3.5
        assert max(gaps) < 4.1
    for signal in result["signal_coverage"]:
        assert sum(row["signal_id"] == signal for row in report["observations"]) >= 4


def test_fault_context_keeps_five_signals_fresh_together_at_observed_link_timing(live_exports, tmp_path):
    from statistics import median
    from vehicle_flight_recorder.discovery import inventory

    binary = live_exports["healthy"].parent.parent / "live-fixture"
    run = subprocess.run([str(binary), "--output", str(tmp_path / "context"),
                          "--workload", "standard_fault_context", "--profile", "can29",
                          "--scenario", "fault_context_cadence"], check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    result = load_session(path)
    report = json.loads((path / "capability.json").read_text())
    assert result["state"] == "complete"
    assert 600 <= report["duration_ns"] / 10**9 < 601
    assert len(result["signal_coverage"]) == 7
    keys = [tx["key"] for tx in report["transactions"]]
    assert keys.count("support") == keys.count("support20") == 1
    assert not {"manifold_pressure", "short_trim_bank1", "long_trim_bank2", "intake_temperature"}.intersection(keys)
    for signal in ["powertrain.engine.rpm", "powertrain.vehicle.speed", "powertrain.engine.calculated_load",
                   "powertrain.throttle.position", "powertrain.fuel.rail_pressure_gauge"]:
        times = [row["receive_ns"] / 10**9 for row in report["observations"]
                 if row["signal_id"] == signal and row["ecu"] == "18DAF110"]
        assert len(times) >= 80
        gaps = [after - before for before, after in zip(times, times[1:])]
        assert median(gaps) < 7
        assert max(gaps) < 8.5
    assert len(inventory(path)["adapter_voltage"]) == 1


@pytest.mark.parametrize("scenario", ["healthy", "timeout", "no_data", "malformed", "oil_nonzero_rpm"])
def test_oil_verification_keeps_read_only_evidence(live_exports, tmp_path, scenario):
    binary = live_exports["healthy"].parent.parent / "live-fixture"
    run = subprocess.run([str(binary), "--output", str(tmp_path / scenario),
                          "--workload", "oil_level_verification", "--profile", "can29",
                          "--scenario", scenario], check=True, capture_output=True, text=True)
    path = Path(run.stdout.strip())
    assert load_session(path)["state"] == "complete"
    report = json.loads((path / "capability.json").read_text())
    evidence = [tx for tx in report["transactions"] if not tx["key"].startswith("init")]
    from vehicle_flight_recorder.oil_probe import COMMANDS
    assert {tx["key"] for tx in evidence} <= {
        "support", "support20", "support40", "rpm", "oil_temperature",
        "coolant", "intake_temperature", "adapter_voltage",
    } | set(COMMANDS)
    if scenario == "healthy":
        probes = report["oil_probe_results"]
        assert [row["candidate_value"] for row in probes] == [7184, 71.03125, None] * 2
        assert [row["status"] for row in probes] == [
            "positive_candidate", "positive_candidate", "negative_response",
            "positive_candidate", "positive_candidate", "no_data",
        ]
        assert [row["request_can"] for row in probes] == ["18DA17F1"] * 3 + ["18DA10F1"] * 3
        assert [tx["key"] for tx in evidence if tx["key"] in COMMANDS] == list(COMMANDS)
        oil = [row for row in report["observations"] if row["signal_id"] == "powertrain.oil.temperature"]
        assert len(oil) >= 5
        assert {row["value"] for row in oil} == {45}
        assert all(row["measurement_unix_ms"] is None for row in oil)
        assert len({row["transaction_id"] for row in oil}) == len(oil)
        assert report["duration_ns"] == 75 * 10**9
        import csv
        columns = ["timestamp_unix_ms", "session_id", "signal_id", "module", "value", "unit",
                   "quality", "transaction_id", "receive_ns", "measurement_unix_ms"]
        original = (path / "observations.jsonl").read_text().splitlines()
        derived = path / "observations.csv"
        with derived.open("w", newline="") as stream:
            writer = csv.writer(stream)
            writer.writerow(columns)
            for line in original:
                row = json.loads(line)
                values = {**row, **row["provenance"]}
                writer.writerow([values[key] for key in columns])
        assert load_session(path)["state"] == "complete"
        derived.write_text(derived.read_text().replace("powertrain.oil.temperature", "unexpected"))
        with pytest.raises(ValidationError, match="oil CSV differs"):
            load_session(path)
    elif scenario == "oil_nonzero_rpm":
        assert not any(tx["key"] in COMMANDS for tx in evidence)
        assert "oil_probe_results" not in report
        assert report["duration_ns"] == 75 * 10**9
    else:
        assert evidence[-1]["outcome"] == ("partial" if scenario == "malformed" else scenario)
        assert report["duration_ns"] < 75 * 10**9
        assert "oil_verification_communication_interrupted" in report["issues"]
