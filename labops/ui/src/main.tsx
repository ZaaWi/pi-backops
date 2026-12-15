import { render } from 'preact';
import { AppShell } from './design/AppShell';
import './design/tokens.css';
import './design/layout.css';
import './design/components.css';
render(<AppShell />, document.getElementById('app')!);
