"""Inspect all cross assets; smoke only the existing native runner target."""
import hashlib,json,os,platform,re,struct,subprocess,sys,tarfile,tempfile,zipfile
from pathlib import Path
SOURCE=os.environ['SOURCE_COMMIT']
assert re.fullmatch('[0-9a-f]{40}',SOURCE)
VERSION='1.3.4-next'
PLATFORMS={'linux_amd64':1,'linux_arm64':1,'darwin_amd64':1,'darwin_arm64':1,
           'windows_amd64':1,'windows_arm64':0,'android_arm64':0,'freebsd_amd64':0}

def executable(archive,wanted):
    if archive.suffix=='.zip':
        with zipfile.ZipFile(archive) as z:
            members=[x for x in z.namelist() if Path(x).name==wanted]
            assert len(members)==1
            return z.read(members[0])
    with tarfile.open(archive) as t:
        members=[x for x in t if x.isfile() and Path(x.name).name==wanted]
        assert len(members)==1
        return t.extractfile(members[0]).read()

def inspect_binary(binary,goos,goarch):
    data=binary.read_bytes()
    if goos in ('linux','android','freebsd'):
        assert data[:6]==b'\x7fELF\x02\x01'
        assert struct.unpack_from('<H',data,18)[0]==({'amd64':62,'arm64':183}[goarch])
    elif goos=='windows':
        assert data[:2]==b'MZ'
        offset=struct.unpack_from('<I',data,60)[0]
        assert data[offset:offset+4]==b'PE\0\0'
        assert struct.unpack_from('<H',data,offset+4)[0]==({'amd64':0x8664,'arm64':0xaa64}[goarch])
    else:
        assert data[:4]==b'\xcf\xfa\xed\xfe'
        assert struct.unpack_from('<I',data,4)[0]==({'amd64':0x1000007,'arm64':0x100000c}[goarch])
    info=subprocess.check_output(['go','version','-m',str(binary)],text=True)
    for value in (f'GOOS={goos}',f'GOARCH={goarch}',f'CGO_ENABLED={PLATFORMS[goos+"_"+goarch]}',
                  f'vcs.revision={SOURCE}',f'main.Commit={SOURCE}',f'main.Version={VERSION}','gms_pure_go'):
        assert value in info,value
    return info

def inspect_assets(assets):
    assert (assets/'source-commit.txt').read_text().strip()==SOURCE
    rows={}
    for line in (assets/'checksums.txt').read_text().splitlines():
        digest,name=line.split();name=name.lstrip('*')
        assert re.fullmatch('[0-9a-f]{64}',digest)
        assert name not in rows and Path(name).name==name
        rows[name]=digest
        assert hashlib.sha256((assets/name).read_bytes()).hexdigest()==digest,name
    darwin=any('_darwin_' in n for n in rows)
    targets=[t for t in PLATFORMS if t.startswith('darwin_')==darwin]
    expected={f'beads_{VERSION}_{t}.'+('zip' if t.startswith('windows_') else 'tar.gz') for t in targets}
    corpus=f'beads_{VERSION}_contract_corpus.tar.gz'
    assert set(rows)==expected | (set() if darwin else {corpus}),rows
    actual={x.name for x in assets.iterdir() if x.name.endswith(('.tar.gz','.zip'))}
    assert actual==set(rows),actual
    evidence=[]
    with tempfile.TemporaryDirectory(prefix='bd-inspect-') as tmp:
        for target in targets:
            goos,goarch=target.split('_');ext='zip' if goos=='windows' else 'tar.gz'
            name=f'beads_{VERSION}_{target}.{ext}'
            binary=Path(tmp)/('bd.exe' if goos=='windows' else 'bd')
            binary.write_bytes(executable(assets/name,binary.name))
            info=inspect_binary(binary,goos,goarch)
            evidence.append({'platform':target,'source':SOURCE,'snapshot':VERSION,'archive':name,
                'archive_sha256':rows[name],'binary_sha256':hashlib.sha256(binary.read_bytes()).hexdigest(),
                'buildinfo':info,'native_execution':False,'published':False})
    Path('asset-evidence.json').write_text(json.dumps({'assets':evidence,'checksums':rows},indent=2)+'\n')
    return rows

def main():
    assets=Path(sys.argv[1]).resolve();target=os.environ['PLATFORM']
    assert target in PLATFORMS
    goos,goarch=target.split('_')
    native_os={'Linux':'linux','Darwin':'darwin','Windows':'windows','FreeBSD':'freebsd'}.get(platform.system())
    if hasattr(sys,'getandroidapilevel'): native_os='android'
    native_arch={'x86_64':'amd64','AMD64':'amd64','arm64':'arm64','aarch64':'arm64','ARM64':'arm64'}.get(platform.machine())
    assert (native_os,native_arch)==(goos,goarch),(platform.system(),platform.machine(),target)
    rows=inspect_assets(assets)
    ext='zip' if goos=='windows' else 'tar.gz'
    name=f'beads_{VERSION}_{target}.{ext}'
    assert name in rows
    archive=assets/name
    wanted='bd.exe' if goos=='windows' else 'bd'
    with tempfile.TemporaryDirectory(prefix='bd-candidate-') as tmp:
        root=Path(tmp);binary=root/wanted
        binary.write_bytes(executable(archive,wanted))
        binary.chmod(0o755)
        buildinfo=inspect_binary(binary,goos,goarch)
        # Clean environment: no inherited BEADS/GC/server/credential selection.
        env={k:os.environ[k] for k in ('PATH','SystemRoot','WINDIR','COMSPEC','PATHEXT') if k in os.environ}
        homedir=root/'home';homedir.mkdir();fixture=root/'fixture';fixture.mkdir()
        env.update(HOME=str(homedir),USERPROFILE=str(homedir),XDG_CONFIG_HOME=str(homedir/'config'),
                   GIT_CONFIG_NOSYSTEM='1',GIT_CONFIG_GLOBAL=os.devnull,
                   BEADS_DIR=str(fixture/'.beads'),BEADS_CEILING_DIRECTORIES=str(root),GIT_CEILING_DIRECTORIES=str(root),
                   BD_DISABLE_METRICS='1',BD_DISABLE_EVENT_FLUSH='1',LANG='C',LC_ALL='C')
        commands=[]
        def run(argv):
            r=subprocess.run(argv,cwd=fixture,env=env,capture_output=True,text=True,timeout=90)
            commands.append({'argv':argv,'exit':r.returncode,'stdout':r.stdout,'stderr':r.stderr})
            assert r.returncode==0,commands[-1]
            return r.stdout
        run([str(binary),'version']);run([str(binary),'--help'])
        if PLATFORMS[target]:
            run(['git','init','-b','main']);run(['git','config','core.hooksPath','.git/hooks'])
            run(['git','-c','user.name=Fixture','-c','user.email=fixture@example.invalid','commit','--allow-empty','-m','fixture'])
            run([str(binary),'init','--quiet','--prefix','fixture','--skip-hooks','--skip-agents'])
            created=json.loads(run([str(binary),'create','Candidate fixture','--type','task','--json']))
            issue=created['id']
            listed=json.loads(run([str(binary),'list','--json']))
            assert any(x['id']==issue for x in listed)
            run([str(binary),'update',issue,'--status','in_progress'])
            run([str(binary),'close',issue])
            shown=json.loads(run([str(binary),'show',issue,'--json']))
            assert shown[0]['status']=='closed'
        evidence={'source':SOURCE,'snapshot':VERSION,'platform':target,'archive':name,
                  'archive_sha256':rows[name],'binary_sha256':hashlib.sha256(binary.read_bytes()).hexdigest(),
                  'buildinfo':buildinfo,'commands':commands,'native':True,
                  'embedded_smoke':bool(PLATFORMS[target]),'published':False}
        Path('native-evidence.json').write_text(json.dumps(evidence,indent=2)+'\n')

if __name__=='__main__': main()
