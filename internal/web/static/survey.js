(function () {
  function initSurveyForm() {
    var form = document.querySelector("form[data-survey-form]");
    if (!form || form.dataset.surveyBound === "1") {
      return;
    }
    form.dataset.surveyBound = "1";

    var main = form.querySelector("#survey_photo");
    var camera = form.querySelector("#survey_photo_camera");
    var preview = form.querySelector("#survey_photo_preview");
    var previewWrap = form.querySelector("#survey_photo_preview_wrap");
    var retake = form.querySelector("#survey_photo_retake");
    var status = form.querySelector("#survey_photo_status");
    var activeReader = null;
    var readGeneration = 0;

    function setStatus(message) {
      if (status) {
        status.textContent = message;
      }
    }

    function cancelRead() {
      readGeneration += 1;
      if (activeReader) {
        activeReader.onload = null;
        activeReader.onerror = null;
        try {
          activeReader.abort();
        } catch (err) {
          // The reader may already have finished; there is nothing left to abort.
        }
        activeReader = null;
      }
    }

    function clearPreview() {
      if (preview) {
        preview.removeAttribute("src");
        preview.removeAttribute("alt");
      }
      if (previewWrap) {
        previewWrap.hidden = true;
      }
    }

    function failPreviewRead() {
      clearPreview();
      setStatus("Не удалось прочитать файл. Выберите файл JPEG или PNG.");
    }

    function showFile(file) {
      cancelRead();
      clearPreview();
      if (!file) {
        setStatus("");
        return;
      }
      if (file.type && file.type !== "image/jpeg" && file.type !== "image/png") {
        if (main) {
          main.value = "";
          main.focus();
        }
        if (camera) {
          camera.value = "";
        }
        setStatus("Выберите файл JPEG или PNG.");
        return;
      }
      var sizeKb = Math.max(1, Math.ceil(file.size / 1024));
      setStatus("Выбрано: " + file.name + " (" + sizeKb + " КБ)");

      var reader = new FileReader();
      var generation = readGeneration;
      activeReader = reader;
      reader.onload = function () {
        if (generation !== readGeneration) {
          return;
        }
        activeReader = null;
        var result = typeof reader.result === "string" ? reader.result : "";
        if (!result) {
          failPreviewRead();
          return;
        }
        if (preview) {
          preview.src = result;
          preview.alt = "Предпросмотр выбранного фото: " + file.name;
        }
        if (previewWrap) {
          previewWrap.hidden = false;
        }
      };
      reader.onerror = function () {
        if (generation !== readGeneration) {
          return;
        }
        activeReader = null;
        failPreviewRead();
      };
      try {
        reader.readAsDataURL(file);
      } catch (err) {
        activeReader = null;
        failPreviewRead();
      }
    }

    function failCameraSelection() {
      if (camera) {
        camera.value = "";
      }
      if (main) {
        main.value = "";
      }
      showFile(null);
      setStatus("Не удалось выбрать фото камерой. Выберите файл JPEG или PNG из галереи.");
      if (main) {
        main.focus();
      }
    }

    if (camera && main) {
      camera.addEventListener("change", function () {
        var files = camera.files;
        var file = files && files[0];
        if (!file) {
          return;
        }
        var transferred = false;
        try {
          var transfer = new DataTransfer();
          transfer.items.add(new File([file], file.name || "camera-photo.jpg", { type: file.type }));
          main.files = transfer.files;
          transferred = !!(main.files && main.files.length > 0);
        } catch (err) {
          transferred = false;
        }
        if (!transferred) {
          failCameraSelection();
          return;
        }
        showFile(main.files[0]);
      });
    }

    if (main) {
      main.addEventListener("change", function () {
        showFile(main.files && main.files[0]);
      });
    }

    if (retake) {
      retake.addEventListener("click", function () {
        if (main) {
          main.value = "";
          main.focus();
        }
        if (camera) {
          camera.value = "";
        }
        showFile(null);
      });
    }

    form.addEventListener("submit", function () {
      setStatus("Отправляется…");
    });
  }

  function surveyFormFromEvent(event) {
    var elt = event && event.detail && event.detail.elt ? event.detail.elt : event ? event.target : null;
    if (!elt) {
      return null;
    }
    if (elt.matches && elt.matches("form[data-survey-form]")) {
      return elt;
    }
    if (elt.closest) {
      return elt.closest("form[data-survey-form]");
    }
    return null;
  }

  function showTransportError(message) {
    var status = document.querySelector("#survey_photo_status");
    if (status) {
      status.textContent = message;
    }
  }

  document.addEventListener("DOMContentLoaded", initSurveyForm);
  document.addEventListener("htmx:afterSwap", initSurveyForm);
  document.addEventListener("htmx:beforeRequest", function (event) {
    var form = surveyFormFromEvent(event);
    if (!form) {
      return;
    }
    var status = form.querySelector("#survey_photo_status") || document.querySelector("#survey_photo_status");
    if (status) {
      status.textContent = "Отправляется…";
    }
  });
  document.addEventListener("htmx:beforeSwap", function (event) {
    var xhr = event.detail && event.detail.xhr;
    if (!xhr) {
      return;
    }
    var contentType = xhr.getResponseHeader("Content-Type") || "";
    if (xhr.status >= 400 && contentType.indexOf("text/html") !== -1) {
      event.detail.shouldSwap = true;
      event.detail.isError = false;
    }
  });
  document.addEventListener("htmx:sendError", function () {
    showTransportError("Ошибка отправки. Проверьте соединение и повторите отправку.");
  });
  document.addEventListener("htmx:responseError", function (event) {
    var xhr = event.detail && event.detail.xhr;
    if (!xhr) {
      return;
    }
    var contentType = xhr.getResponseHeader("Content-Type") || "";
    if (contentType.indexOf("text/html") === -1) {
      showTransportError("Ошибка отправки. Проверьте соединение и повторите отправку.");
    }
  });
})();
