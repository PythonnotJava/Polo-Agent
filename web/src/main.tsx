import React from 'react';
import ReactDOM from 'react-dom/client';
import './styles.css';
import { App, RunDrawer } from './App';
import { DialogHost } from './DialogHost';

ReactDOM.createRoot(document.getElementById('root')!).render(
  <React.StrictMode>
    <App />
    <RunDrawer />
    <DialogHost />
  </React.StrictMode>,
);
