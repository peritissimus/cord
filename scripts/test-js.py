#!/usr/bin/env python3
"""Smoke-test the Cord interpreter. --phone uses a temporary Settings search."""
import argparse
import runpy
import statistics
import time
from pathlib import Path

client = runpy.run_path(str(Path(__file__).with_name('bench-sessions.py')))['client']


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary', nargs='?', default='build/cordd')
    parser.add_argument('--phone', action='store_true', help='Use an idle phone with Settings closed')
    args = parser.parse_args()
    with client(args.binary, 71) as request:
        def js(code, **options):
            response = request('tools/call', dict(name='js', arguments=dict(code=code, **options)))
            return response['content'][0]['text']

        def failure(code, message, **options):
            try:
                js(code, **options)
            except RuntimeError as err:
                if message not in str(err):
                    raise
                return
            raise AssertionError('unexpected success')

        assert js('const value = await Promise.resolve(42); value') == '42'
        assert js('value + 1') == '43'
        with client(args.binary, 72) as other:
            response = other('tools/call', dict(name='js', arguments=dict(code='typeof value')))
            assert response['content'][0]['text'] == 'undefined'
        assert js('value') == '42'
        failure('throw ""', 'exception')
        assert js('typeof value', reset=True) == 'undefined'
        failure('while(true){}', 'reset', timeout_ms=250)
        assert js('1 + 1') == '2'
        assert js('""') == '""'
        print('Persistence, client isolation, reset and interruption passed', flush=True)
        if not args.phone:
            return

        def timed(code):
            start = time.monotonic()
            result = js(code)
            return round((time.monotonic() - start) * 1000, 1), result

        def measure(name, code, n=5):
            samples = [timed(code)[0] for _ in range(n)]
            print(name, 'median', statistics.median(samples), 'ms', samples, flush=True)

        session = 'cord-js-test'
        try:
            elapsed, result = timed('const a=await cord.app("settings",{background:true,session:"cord-js-test"}); a.app')
            assert result == 'com.android.settings'
            print('Launch', elapsed, 'ms', flush=True)
            shot = request('tools/call', dict(name='js', arguments=dict(code='a.screenshot()')))
            assert any(c['type']=='image' and c['data'] for c in shot['content'])
            measure('Snapshot', 'a.snapshot().elements.length')
            measure('Fresh snapshot', 'a.snapshot({fresh:true}).elements.length')
            assert js('const button=a.find("animated_hint",{exact:true}); button.read().label') == 'Search'
            assert js('a.snapshot({fresh:true}).elements.some(e=>e.ref===button.ref)') == 'true'
            phone_awake = 'asleep' not in js('const scan=a.collect({pages:3,images:true}); scan.error||""')
            if phone_awake:
                assert js('scan.pages.length>1 && scan.pages.every(p=>p.text.length)') == 'true'
                assert js('a.collect({pages:9,direction:"down"}).stopped') == 'end'
                js('a.waitFor("animated_hint",{exact:true})')
            else:
                print('Phone asleep, scan skipped', flush=True)
            js('const button2=a.find("animated_hint",{exact:true})')
            print('Saved ref tap', timed('await a.ref(button2.ref).tap()')[0], 'ms', flush=True)
            assert js('a.waitFor("search_src_text"); a.editor.read().text.length') == '0'
            failure('button.tap()', 'stale')
            js('let flag=false')
            measure('Direct replacement', '''flag=!flag; a.editor.fill(flag ? "i'd like café 🍀" : "try tea")''')
            assert js('a.editor.read().text') == "i'd like café 🍀"
            assert js('a.editor.selectText("🍀"); a.editor.insert("tea"); a.editor.read().text') == "i'd like café tea"
            assert js('a.editor.undo(); a.editor.read().text') == "i'd like café 🍀"
            assert js('a.editor.replace("like","love"); a.editor.read().text') == "i'd love café 🍀"
            assert js('a.editor.moveTo(2); a.editor.read().start') == '2'
            assert js('a.editor.moveToEnd(); a.editor.read().end') == '16'
            measure('Five edits', '''a.editor.fill("abc");a.editor.select(1,2);a.editor.insert("d");a.editor.replace("d","f");a.editor.undo()''')
            assert js('a.editor.read().text') == 'adc'
            assert js('a.editor.clear();a.editor.read().text.length') == '0'
            js('a.close()')
            failure('a.snapshot()', 'unknown app handle')
            js('const b=cord.app("settings",{session:"cord-js-test"})')
            assert js('''if (b.exists("animated_hint",{exact:true})) {
                b.find("animated_hint",{exact:true}).tap()
                b.editor.fill("test")
                b.editor.replace("test","done")
            }
            b.editor.read().text''') == 'done'
            assert js('b.editor.clear(); b.editor.read().text.length') == '0'
            js('b.close()')
            print('Reference reuse, stale refusal, selection, insertion, undo and close passed')
        finally:
            sessions = request('tools/call', dict(name='list_sessions', arguments={}))['content'][0]['text']
            if session + ' (display ' in sessions:
                request('tools/call', dict(name='close_session', arguments=dict(session=session)))


if __name__ == '__main__':
    main()
