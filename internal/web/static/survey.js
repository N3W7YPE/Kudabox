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
    var objectUrl = null;

    function releasePreview() {
      if (objectUrl) {
        URL.revokeObjectURL(objectUrl);
        objectUrl = null;
      }
    }

    function showFile(file) {
      releasePreview();
      if (!file) {
        if (preview) {
          preview.removeAttribute("src");
        }
        if (previewWrap) {
          previewWrap.hidden = true;
        }
        if (status) {
          status.textContent = "";
        }
        return;
      }
      if (status) {
        var sizeKb = Math.max(1, Math.ceil(file.size / 1024));
        if (file.type && file.type !== "image/jpeg" && file.type !== "image/png") {
          status.textContent = "Выберите файл JPEG или PNG.";
        } else {
          status.textContent = "Выбрано: " + file.name + " (" + sizeKb + " КБ)";
        }
      }
      if (preview) {
        objectUrl = URL.createObjectURL(file);
        preview.src = objectUrl;
        preview.alt = "Предпросмотр выбранного фото: " + file.name;
      }
      if (previewWrap) {
        previewWrap.hidden = false;
      }
    }

    if (camera && main) {
      camera.addEventListener("change", function () {
        var files = camera.files;
        if (!files || !files[0]) {
          return;
        }
        var file = files[0];
        try {
          var transfer = new DataTransfer();
          transfer.items.add(new File([file], file.name || "camera-photo.jpg", { type: file.type }));
          main.files = transfer.files;
        } catch (err) {
          // Older browsers: keep camera file preview only, main input remains primary.
        }
        showFile(file);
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
  }

  function showTransportError(message) {
    var status = document.querySelector("#survey_photo_status");
    if (status) {
      status.textContent = message;
    }
  }

  document.addEventListener("DOMContentLoaded", initSurveyForm);
  document.addEventListener("htmx:afterSwap", initSurveyForm);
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
    showTransportError("Не удалось отправить форму. Проверьте соединение и повторите отправку.");
  });
  document.addEventListener("htmx:responseError", function (event) {
    var xhr = event.detail && event.detail.xhr;
    if (!xhr) {
      return;
    }
    var contentType = xhr.getResponseHeader("Content-Type") || "";
    if (contentType.indexOf("text/html") === -1) {
      showTransportError(xhr.responseText || "Не удалось отправить форму. Повторите попытку.");
    }
  });
})();
