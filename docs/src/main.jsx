import React, { useCallback, useEffect, useState } from 'react';
import { createRoot } from 'react-dom/client';
import { ThemeProvider, createTheme } from '@mui/material/styles';
import {
  Alert,
  Box,
  ButtonBase,
  BottomNavigation,
  BottomNavigationAction,
  Chip,
  CircularProgress,
  Container,
  CssBaseline,
  IconButton,
  List,
  ListItem,
  Menu,
  MenuItem,
  Paper,
  Typography,
} from '@mui/material';
import LanguageRounded from '@mui/icons-material/LanguageRounded';
import RefreshRounded from '@mui/icons-material/RefreshRounded';
import PlayArrowRounded from '@mui/icons-material/PlayArrowRounded';
import DnsRounded from '@mui/icons-material/DnsRounded';
import KeyboardArrowDownRounded from '@mui/icons-material/KeyboardArrowDownRounded';
import './style.css';

if ('serviceWorker' in navigator && import.meta.env.PROD) {
  window.addEventListener('load', () => {
    navigator.serviceWorker.register(`${import.meta.env.BASE_URL}sw.js`).catch((error) => {
      console.error('Не удалось зарегистрировать service worker:', error);
    });
  });
}

const REFRESH_MS = 30_000;

const theme = createTheme({
  palette: {
    mode: 'dark',
    primary: { main: '#d0bcff', light: '#eaddff', dark: '#b69df8' },
    background: { default: '#141218', paper: '#211f26' },
    text: { primary: '#e6e0e9', secondary: '#cac4d0' },
    success: { main: '#9bd7ad', light: '#d7f2df', dark: '#386a4f' },
    warning: { main: '#f4bd70', light: '#ffddb3', dark: '#8a4f00' },
    error: { main: '#ffb4ab', light: '#ffdad6', dark: '#ba1a1a' },
  },
  shape: { borderRadius: 20 },
  typography: {
    fontFamily: 'Roboto, "Segoe UI", sans-serif',
    h1: { fontSize: '1.35rem', fontWeight: 500 },
    body1: { fontSize: '0.95rem' },
  },
  components: {
    MuiBottomNavigation: {
      styleOverrides: {
        root: { width: '100%', height: 76, backgroundColor: '#211f26' },
      },
    },
    MuiBottomNavigationAction: {
      styleOverrides: {
        root: {
          maxWidth: 'none',
          color: '#cac4d0',
          '&.Mui-selected': { color: '#d0bcff' },
        },
      },
    },
    MuiChip: {
      styleOverrides: {
        root: { borderRadius: 999, fontWeight: 500 },
      },
    },
  },
});

function normalizeSites(data) {
  if (Array.isArray(data)) return data;
  if (Array.isArray(data?.sites)) return data.sites;
  return [];
}

function getStatus(payload, response) {
  if (!response.ok || payload?.online === false) {
    return { label: 'Недоступен', color: 'error', message: `HTTP ${response.status}` };
  }

  const value = typeof payload === 'string' ? payload : payload?.status ?? payload?.state;
  const normalized = String(value ?? '').trim().toLowerCase();
  if (normalized === 'ready' || normalized === 'stopped') return { label: 'Доступно', color: 'success', message: value };
  if (normalized.includes('running')) return { label: 'В работе', color: 'warning', message: value };
  if (normalized.includes('stopping...') || normalized.includes('stopping')) {
    return { label: 'Останавливается', color: 'warning', message: value };
  }
  return { label: 'Недоступен', color: 'error', message: value || 'Неизвестный статус' };
}

function App() {
  const [tab, setTab] = useState(0);
  const [sites, setSites] = useState([]);
  const [states, setStates] = useState({});
  const [loading, setLoading] = useState(true);
  const [configError, setConfigError] = useState('');
  const [serverMenuAnchor, setServerMenuAnchor] = useState(null);
  const [selectedServer, setSelectedServer] = useState(null);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      const response = await fetch(`${import.meta.env.BASE_URL}sites.json?t=${Date.now()}`, { cache: 'no-store' });
      if (!response.ok) throw new Error(`Не удалось загрузить sites.json (HTTP ${response.status})`);
      const list = normalizeSites(await response.json());
      setSites(list);
      setConfigError(list.length ? '' : 'Добавьте сайты в sites.json');

      const results = await Promise.all(list.map(async (site, index) => {
        const address = site.address ?? site.url;
        const key = site.name || address || `Сайт ${index + 1}`;
        if (!address) return [key, { label: 'Недоступен', color: 'error', message: 'Не указан адрес' }];
        try {
          const statusResponse = await fetch(`${String(address).replace(/\/+$/, '')}/status`, { cache: 'no-store' });
          const contentType = statusResponse.headers.get('content-type') || '';
          const payload = contentType.includes('json') ? await statusResponse.json() : await statusResponse.text();
          return [key, getStatus(payload, statusResponse)];
        } catch {
          return [key, { label: 'Недоступен', color: 'error', message: 'Нет соединения' }];
        }
      }));
      setStates(Object.fromEntries(results));
    } catch (error) {
      setConfigError(error.message || 'Не удалось загрузить список сайтов');
      setSites([]);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    refresh();
    const timer = window.setInterval(refresh, REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [refresh]);

  const availableSites = sites.filter((site, index) => {
    const name = site.name || site.address || site.url || `Сайт ${index + 1}`;
    return states[name]?.label === 'Доступно';
  });

  return (
    <ThemeProvider theme={theme}>
      <Box className="app-shell">
        <CssBaseline />
        {tab === 0 ? (
          <Container component="main" maxWidth={false} className="main-content">
            <Box className="page-heading">
              <Typography component="h1" variant="h1">Ваши сайты</Typography>
              <IconButton aria-label="Обновить статусы" onClick={refresh} color="primary" size="large">
                {loading ? <CircularProgress size={22} color="inherit" /> : <RefreshRounded />}
              </IconButton>
            </Box>

            {configError ? (
              <Alert severity={loading ? 'info' : 'warning'} variant="outlined" sx={{ borderRadius: 4 }}>
                {loading ? 'Загружаем сайты…' : configError}
              </Alert>
            ) : (
              <List disablePadding className="site-list" aria-live="polite">
                {sites.map((site, index) => {
                  const address = site.address ?? site.url;
                  const name = site.name || address || `Сайт ${index + 1}`;
                  const state = states[name];
                  return (
                    <ListItem key={`${name}-${index}`} disablePadding>
                      <Paper elevation={0} className="site-pill">
                        <LanguageRounded className="site-icon" />
                        <Box className="site-copy">
                          <Typography className="site-name" noWrap>{name}</Typography>
                          <Typography className="site-detail" noWrap>{state?.message || (loading ? 'Проверяем…' : '/status')}</Typography>
                        </Box>
                        <Chip
                          size="small"
                          label={state?.label || 'Проверяем'}
                          color={state?.color || 'default'}
                          className="site-status"
                        />
                      </Paper>
                    </ListItem>
                  );
                })}
              </List>
            )}
          </Container>
        ) : (
          <Container component="main" maxWidth={false} className="main-content server-page">
            <Paper elevation={0} className="site-pill server-selector">
              <ButtonBase
                className="server-select-button"
                sx={{ px: 2, py: 1.5, gap: 1.75, justifyContent: 'flex-start' }}
                onClick={(event) => setServerMenuAnchor(event.currentTarget)}
                aria-haspopup="listbox"
                aria-expanded={Boolean(serverMenuAnchor)}
              >
                <DnsRounded className="site-icon" />
                <Typography className="site-name" noWrap>
                  {selectedServer?.name || 'Выберите сервер'}
                </Typography>
                <KeyboardArrowDownRounded className="server-select-arrow" />
              </ButtonBase>
            </Paper>
            <Menu
              anchorEl={serverMenuAnchor}
              open={Boolean(serverMenuAnchor)}
              onClose={() => setServerMenuAnchor(null)}
              slotProps={{ paper: { className: 'server-menu-paper' } }}
            >
              {availableSites.map((site, index) => {
                const address = site.address ?? site.url;
                const name = site.name || address || `Сайт ${index + 1}`;
                return (
                  <MenuItem
                    key={`${name}-${index}`}
                    selected={selectedServer?.name === name}
                    className="server-menu-item"
                    onClick={() => {
                      setSelectedServer({ name, address });
                      setServerMenuAnchor(null);
                    }}
                  >
                    <Paper elevation={0} className="site-pill server-option-pill">
                      <LanguageRounded className="site-icon" />
                      <Typography className="site-name" noWrap>{name}</Typography>
                      <Chip size="small" label="Доступно" color="success" className="site-status" />
                    </Paper>
                  </MenuItem>
                );
              })}
            </Menu>
            {selectedServer?.address && (
              <Box className="server-frame-wrap">
                <iframe
                  className="server-frame"
                  src={selectedServer.address}
                  title={`Главная страница: ${selectedServer.name}`}
                  allow="fullscreen"
                />
              </Box>
            )}
          </Container>
        )}

        <Paper component="nav" elevation={3} className="bottom-nav-wrap" aria-label="Навигация">
          <BottomNavigation value={tab} onChange={(_, value) => setTab(value)} showLabels>
            <BottomNavigationAction label="Сайты" icon={<LanguageRounded />} />
            <BottomNavigationAction label="Запуск" icon={<PlayArrowRounded />} />
          </BottomNavigation>
        </Paper>
      </Box>
    </ThemeProvider>
  );
}

createRoot(document.getElementById('root')).render(<App />);
